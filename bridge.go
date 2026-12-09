package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// discordAPI is the part of *discordgo.Session the bridge uses.
type discordAPI interface {
	ChannelMessage(channelID, messageID string, options ...discordgo.RequestOption) (*discordgo.Message, error)
	ChannelMessageSendComplex(channelID string, data *discordgo.MessageSend, options ...discordgo.RequestOption) (*discordgo.Message, error)
	ChannelEditComplex(channelID string, data *discordgo.ChannelEdit, options ...discordgo.RequestOption) (*discordgo.Channel, error)
	ThreadJoin(id string, options ...discordgo.RequestOption) error
	ThreadMemberAdd(threadID, memberID string, options ...discordgo.RequestOption) error
}

// bridge is driven by a single goroutine (see main): every method runs alone, never two at once.
type bridge struct {
	dc    discordAPI
	gh    *gitHub
	st    *state
	forum string // the #help forum channel
	tag   string // the moderators-only tag that links a thread
	files string // owner/name of the repository images are copied to; empty: images stay links
	wait  func(time.Duration)

	followers []string // Discord user IDs added to every new #help thread, so they get all its replies
}

// follow adds the followers to a thread just opened in the forum. A failure is only logged.
func (b *bridge) follow(ch *discordgo.Channel) {
	if ch == nil || ch.ParentID != b.forum {
		return
	}
	for _, u := range b.followers {
		if err := b.dc.ThreadMemberAdd(ch.ID, u); err != nil {
			log.Printf("thread %s: add follower %s: %v", ch.ID, u, err)
		}
	}
}

var noMentions = &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}}

func (b *bridge) send(channel, content string) (*discordgo.Message, error) {
	return b.dc.ChannelMessageSendComplex(channel, &discordgo.MessageSend{Content: content, AllowedMentions: noMentions})
}

// onThread opens the issue when a moderator puts the tag on a #help thread. It fires on every thread
// change (rename, archive...), so "tag present and thread not linked yet" is the whole test.
func (b *bridge) onThread(ch *discordgo.Channel, created bool) error {
	if ch == nil || ch.ParentID != b.forum || !slices.Contains(ch.AppliedTags, b.tag) || b.st.Threads[ch.ID] != nil {
		return nil
	}
	threadURL := fmt.Sprintf("https://discord.com/channels/%s/%s", ch.GuildID, ch.ID)
	starter, err := b.starter(ch.ID, created)
	if err != nil {
		return err
	}
	is, err := b.gh.createIssue(issueTitle(ch.Name), issueBody(starter, threadURL, b.attach(ch.ID, ch.ID, threadURL)))
	if err != nil {
		return fmt.Errorf("thread %s: %w", ch.ID, err)
	}
	l := &link{Issue: is.Number, URL: is.HTMLURL}
	b.st.Threads[ch.ID] = l
	if err := b.st.save(); err != nil {
		return fmt.Errorf("issue #%d opened for thread %s but not saved, it may be opened twice: %w", is.Number, ch.ID, err)
	}
	log.Printf("thread %s linked to issue #%d", ch.ID, is.Number)
	if err := b.dc.ThreadJoin(ch.ID); err != nil {
		log.Printf("thread %s: join: %v", ch.ID, err)
	}
	// Nothing goes to GitHub before this notice is up: Notice stays empty and onMessage drops everything.
	msg, err := b.send(ch.ID, noticeText(is.Number, is.HTMLURL))
	if err != nil {
		return fmt.Errorf("thread %s: notice not posted, its messages stay on Discord: %w", ch.ID, err)
	}
	l.Notice = msg.ID
	return b.st.save()
}

// starter is the thread's first message: in a forum it has the thread's ID. A thread created with the
// tag already on can arrive before its first message is readable, so a new thread gets a few tries.
func (b *bridge) starter(thread string, created bool) (*discordgo.Message, error) {
	tries := 1
	if created {
		tries = 4
	}
	for i := 0; ; i++ {
		m, err := b.dc.ChannelMessage(thread, thread)
		var re *discordgo.RESTError
		if errors.As(err, &re) && re.Response != nil && re.Response.StatusCode == http.StatusNotFound {
			if i+1 < tries {
				b.wait(2 * time.Second)
				continue
			}
			return nil, nil // deleted: the issue says so
		}
		return m, err
	}
}

// after compares two Discord IDs (snowflakes), which grow with time.
func after(a, b string) bool {
	x, err1 := strconv.ParseUint(a, 10, 64)
	y, err2 := strconv.ParseUint(b, 10, 64)
	return err1 == nil && err2 == nil && x > y
}

func (b *bridge) onMessage(m *discordgo.Message) error {
	l := b.st.Threads[m.ChannelID]
	if l == nil || l.Notice == "" || m.Author == nil || m.Author.Bot || !after(m.ID, l.Notice) {
		return nil
	}
	if m.Type != discordgo.MessageTypeDefault && m.Type != discordgo.MessageTypeReply {
		return nil
	}
	if strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0 {
		return nil
	}
	url := messageURL(m.GuildID, m.ChannelID, m.ID)
	return b.gh.addComment(l.Issue, commentBody(m, url, b.attach(m.ChannelID, m.ID, url)))
}

const maxImage = 10 << 20

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// attach copies images into the files repository, where GitHub keeps them, and shows them in place.
// Other files, and any image that could not be copied, are named with a link to Discord.
func (b *bridge) attach(thread, msg, url string) attach {
	return func(a *discordgo.MessageAttachment) string {
		if b.files == "" || !strings.HasPrefix(a.ContentType, "image/") || a.Size > maxImage {
			return fileLink(a, url)
		}
		path := fmt.Sprintf("%s/%s-%s-%s", thread, msg, a.ID, unsafeName.ReplaceAllString(a.Filename, "_"))
		raw, err := b.gh.upload(b.files, path, a.URL, maxImage)
		if err != nil {
			log.Printf("thread %s: image %s not copied: %v", thread, a.ID, err)
			return fileLink(a, url)
		}
		return fmt.Sprintf("![%s](%s)", strings.NewReplacer("[", "", "]", "").Replace(a.Filename), raw)
	}
}

// poll copies new GitHub comments into their threads and archives threads whose issue was closed.
// A cursor moves only once Discord took the message, so a failed post is tried again next time.
func (b *bridge) poll() error {
	if b.st.CommentsSince == "" { // first start: begin now, never replay the repository's history
		now := time.Now().UTC().Format(time.RFC3339)
		b.st.CommentsSince, b.st.ClosedSince = now, now
		return b.st.save()
	}
	thread := map[int]string{}
	for id, l := range b.st.Threads {
		thread[l.Issue] = id
	}
	cs, err := b.gh.commentsSince(b.st.CommentsSince)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if c.ID <= b.st.LastComment {
			continue
		}
		// The repository-wide list also holds pull request comments: only linked issues count.
		if id, ok := thread[c.issueNumber()]; ok && !strings.Contains(c.Body, marker) {
			if _, err := b.send(id, discordText(c)); err != nil {
				return fmt.Errorf("comment %d to thread %s: %w", c.ID, id, err)
			}
		}
		b.st.LastComment, b.st.CommentsSince = c.ID, c.Created
		if err := b.st.save(); err != nil {
			return err
		}
	}
	is, err := b.gh.closedSince(b.st.ClosedSince)
	if err != nil {
		return err
	}
	for _, i := range is {
		// shortcut: a reopened issue does not unarchive its thread, and closing it again says nothing.
		if id, ok := thread[i.Number]; ok && !b.st.Threads[id].Closed {
			if _, err := b.send(id, closedText(i.Number, i.HTMLURL)); err != nil {
				return fmt.Errorf("issue #%d closed, thread %s: %w", i.Number, id, err)
			}
			archived := true
			if _, err := b.dc.ChannelEditComplex(id, &discordgo.ChannelEdit{Archived: &archived}); err != nil {
				log.Printf("thread %s: archive: %v", id, err)
			}
			b.st.Threads[id].Closed = true
		}
		b.st.ClosedSince = i.Updated
		if err := b.st.save(); err != nil {
			return err
		}
	}
	return nil
}
