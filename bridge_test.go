package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

type fakeDiscord struct {
	starters map[string]*discordgo.Message
	sent     []string // "thread: content"
	archived []string
	added    []string // "thread:user"
	failSend bool
	nextID   int
}

func (f *fakeDiscord) ChannelMessage(ch, id string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	if m := f.starters[id]; m != nil {
		return m, nil
	}
	return nil, &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusNotFound}}
}

func (f *fakeDiscord) ChannelMessageSendComplex(ch string, d *discordgo.MessageSend, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	if f.failSend {
		return nil, fmt.Errorf("discord down")
	}
	if d.AllowedMentions == nil || len(d.AllowedMentions.Parse) != 0 {
		return nil, fmt.Errorf("a message must allow no mentions")
	}
	f.nextID++
	f.sent = append(f.sent, ch+": "+d.Content)
	return &discordgo.Message{ID: fmt.Sprint(5000 + f.nextID)}, nil
}

func (f *fakeDiscord) ChannelEditComplex(ch string, d *discordgo.ChannelEdit, _ ...discordgo.RequestOption) (*discordgo.Channel, error) {
	if d.Archived != nil && *d.Archived {
		f.archived = append(f.archived, ch)
	}
	return &discordgo.Channel{ID: ch}, nil
}

func (f *fakeDiscord) ThreadJoin(string, ...discordgo.RequestOption) error { return nil }

func (f *fakeDiscord) ThreadMemberAdd(thread, user string, _ ...discordgo.RequestOption) error {
	f.added = append(f.added, thread+":"+user)
	return nil
}

func TestFollowersAreAddedToForumThreadsOnly(t *testing.T) {
	b, fd, _ := setup(t)
	b.followers = []string{"42", "43"}
	b.follow(&discordgo.Channel{ID: "200", ParentID: "100"})
	b.follow(&discordgo.Channel{ID: "201", ParentID: "999"})
	if want := []string{"200:42", "200:43"}; !slices.Equal(fd.added, want) {
		t.Fatalf("added %v, want %v", fd.added, want)
	}
}

// fakeGitHub records what the bridge posts and serves the comments and closed issues a test sets.
type fakeGitHub struct {
	mu       sync.Mutex
	issues   []map[string]string
	comments map[int][]string
	list     []comment
	closed   []issue
	queries  []string
	uploads  map[string][]byte
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var in map[string]string
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &in)
	}
	switch {
	case r.URL.Path == "/img.png":
		w.Write([]byte("PNGDATA"))
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/o/files/contents/"):
		path := strings.TrimPrefix(r.URL.Path, "/repos/o/files/contents/")
		data, _ := base64.StdEncoding.DecodeString(in["content"])
		g.uploads[path] = data
		fmt.Fprintf(w, `{"content":{"download_url":"https://raw.example/%s"}}`, path)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues":
		g.issues = append(g.issues, in)
		n := len(g.issues) + 40
		fmt.Fprintf(w, `{"number":%d,"html_url":"https://github.com/o/r/issues/%d"}`, n, n)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
		var n int
		fmt.Sscanf(r.URL.Path, "/repos/o/r/issues/%d/comments", &n)
		g.comments[n] = append(g.comments[n], in["body"])
		w.Write([]byte(`{}`))
	case r.URL.Path == "/repos/o/r/issues/comments":
		g.queries = append(g.queries, r.URL.RawQuery)
		json.NewEncoder(w).Encode(g.list)
	case r.URL.Path == "/repos/o/r/issues":
		json.NewEncoder(w).Encode(g.closed)
	default:
		http.NotFound(w, r)
	}
}

func setup(t *testing.T) (*bridge, *fakeDiscord, *fakeGitHub) {
	fg := &fakeGitHub{comments: map[int][]string{}, uploads: map[string][]byte{}}
	srv := httptest.NewServer(fg)
	t.Cleanup(srv.Close)
	st, err := loadState(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDiscord{starters: map[string]*discordgo.Message{}}
	b := &bridge{dc: fd, gh: &gitHub{api: srv.URL, repo: "o/r", token: "t", http: srv.Client()}, st: st,
		forum: "100", tag: "7", files: "o/files", wait: func(time.Duration) {}}
	imgURL = srv.URL + "/img.png"
	return b, fd, fg
}

var imgURL string

func thread(tags ...string) *discordgo.Channel {
	return &discordgo.Channel{ID: "1000", GuildID: "9", ParentID: "100", Name: "Backup fails @here", AppliedTags: tags}
}

func TestTagOpensOneIssueAndWarnsTheThread(t *testing.T) {
	b, fd, fg := setup(t)
	fd.starters["1000"] = &discordgo.Message{ID: "1000", ChannelID: "1000", Content: "It fails, cc @alice",
		Author: &discordgo.User{Username: "bob"}, Attachments: []*discordgo.MessageAttachment{{Filename: "log.txt"}}}

	if err := b.onThread(thread(), true); err != nil || len(fg.issues) != 0 {
		t.Fatalf("an untagged thread must open nothing: %v %v", err, fg.issues)
	}
	other := thread("7")
	other.ParentID = "200"
	if b.onThread(other, true); len(fg.issues) != 0 {
		t.Fatal("a thread of another forum must open nothing")
	}
	for range 3 { // every later thread change (rename, archive) arrives as an update too
		if err := b.onThread(thread("3", "7"), false); err != nil {
			t.Fatal(err)
		}
	}
	if len(fg.issues) != 1 {
		t.Fatalf("issues opened: %d, want 1", len(fg.issues))
	}
	is := fg.issues[0]
	if is["title"] != "Backup fails @\u200bhere" {
		t.Errorf("title %q", is["title"])
	}
	for _, want := range []string{"It fails, cc @\u200balice", "`log.txt`", "https://discord.com/channels/9/1000", "**bob**", marker} {
		if !strings.Contains(is["body"], want) {
			t.Errorf("issue body lacks %q:\n%s", want, is["body"])
		}
	}
	if len(fd.sent) != 1 || !strings.Contains(fd.sent[0], "publicly") || !strings.Contains(fd.sent[0], "#41") {
		t.Fatalf("notice: %v", fd.sent)
	}
	again, _ := loadState(b.st.path)
	if l := again.Threads["1000"]; l == nil || l.Issue != 41 || l.Notice == "" {
		t.Fatalf("saved link: %+v", l)
	}
}

func TestDeletedStarterStillOpensTheIssue(t *testing.T) {
	b, _, fg := setup(t)
	tries := 0
	b.wait = func(time.Duration) { tries++ }
	if err := b.onThread(thread("7"), true); err != nil {
		t.Fatal(err)
	}
	if tries != 3 || len(fg.issues) != 1 || !strings.Contains(fg.issues[0]["body"], "no longer on Discord") {
		t.Fatalf("tries %d, issues %v", tries, fg.issues)
	}
}

func TestOnlyLaterHumanMessagesBecomeComments(t *testing.T) {
	b, _, fg := setup(t)
	b.st.Threads["1000"] = &link{Issue: 41, Notice: "5001"}
	user := &discordgo.User{Username: "bob"}
	msgs := []*discordgo.Message{
		{ID: "4000", ChannelID: "1000", Content: "before the notice", Author: user},
		{ID: "6000", ChannelID: "1000", Content: "from a bot", Author: &discordgo.User{Bot: true}},
		{ID: "6001", ChannelID: "1000", Content: "pinned", Author: user, Type: discordgo.MessageTypeChannelPinnedMessage},
		{ID: "6002", ChannelID: "1000", Content: "  ", Author: user},
		{ID: "6003", ChannelID: "2000", Content: "unlinked thread", Author: user},
		{ID: "6004", ChannelID: "1000", Content: "Still broken, @carol", Author: user, Member: &discordgo.Member{Nick: "Bobby"}},
	}
	for _, m := range msgs {
		if err := b.onMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	got := fg.comments[41]
	if len(got) != 1 || !strings.Contains(got[0], "**Bobby** [on Discord](https://discord.com/channels/") ||
		!strings.Contains(got[0], "Still broken, @\u200bcarol") || !strings.HasSuffix(got[0], marker) {
		t.Fatalf("comments: %q", got)
	}
}

func TestPollRelaysCommentsOnceAndArchivesClosedIssues(t *testing.T) {
	b, fd, fg := setup(t)
	if err := b.poll(); err != nil || b.st.CommentsSince == "" || len(fg.queries) != 0 {
		t.Fatal("the first poll only sets the cursors to now", err)
	}
	b.st.Threads["1000"] = &link{Issue: 41, Notice: "5001"}
	c := func(id int64, issueNo int, body string) comment {
		cm := comment{ID: id, Body: body, HTMLURL: fmt.Sprintf("https://github.com/o/r/issues/%d#c%d", issueNo, id),
			IssueURL: fmt.Sprintf("https://api.github.com/repos/o/r/issues/%d", issueNo), Created: fmt.Sprintf("2026-12-09T10:00:%02dZ", id%60)}
		cm.User.Login = "gary"
		return cm
	}
	fg.list = []comment{
		c(11, 41, "Fixed in v1 <!-- hidden template -->"),
		c(12, 41, "**bob** on Discord ... "+marker),
		c(13, 99, "a pull request comment"),
		c(14, 41, strings.Repeat("x", 3000)),
	}

	fd.failSend = true
	if err := b.poll(); err == nil || b.st.LastComment != 0 {
		t.Fatalf("a failed post must not move the cursor: %v %d", err, b.st.LastComment)
	}
	fd.failSend = false
	if err := b.poll(); err != nil {
		t.Fatal(err)
	}
	if len(fd.sent) != 2 || !strings.Contains(fd.sent[0], "**gary** on GitHub:\nFixed in v1\n<https://github.com/o/r/issues/41#c11>") ||
		strings.Contains(fd.sent[0], "hidden") || len([]rune(fd.sent[1])) > 2000 {
		t.Fatalf("sent: %q", fd.sent)
	}
	if b.st.LastComment != 14 || b.st.CommentsSince != "2026-12-09T10:00:14Z" {
		t.Fatalf("cursor %d %s", b.st.LastComment, b.st.CommentsSince)
	}
	if b.poll(); len(fd.sent) != 2 {
		t.Fatal("a comment must reach Discord once")
	}

	fg.closed = []issue{{Number: 41, HTMLURL: "https://github.com/o/r/issues/41", Updated: "2026-12-09T11:00:00Z"}, {Number: 7, Updated: "2026-12-09T11:00:01Z"}}
	for range 2 {
		if err := b.poll(); err != nil {
			t.Fatal(err)
		}
	}
	if len(fd.sent) != 3 || !strings.Contains(fd.sent[2], "was closed") || len(fd.archived) != 1 || !b.st.Threads["1000"].Closed ||
		b.st.ClosedSince != "2026-12-09T11:00:01Z" {
		t.Fatalf("sent %q, archived %v, state %+v", fd.sent, fd.archived, b.st)
	}
}

func TestAppJWTVerifies(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	jwt, err := appJWT("123", key, time.Unix(1_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatal(err)
	}
	if string(claims) != `{"exp":1000540,"iat":999940,"iss":"123"}` {
		t.Fatalf("claims %s", claims)
	}
}

func TestImagesAreCopiedToGitHub(t *testing.T) {
	b, _, fg := setup(t)
	b.st.Threads["1000"] = &link{Issue: 41, Notice: "5001"}
	m := &discordgo.Message{ID: "6000", ChannelID: "1000", GuildID: "9", Content: "see", Author: &discordgo.User{Username: "bob"},
		Attachments: []*discordgo.MessageAttachment{
			{ID: "1", Filename: "my shot [1].png", ContentType: "image/png", URL: imgURL, Size: 7},
			{ID: "2", Filename: "log.txt", ContentType: "text/plain", URL: imgURL, Size: 7},
			{ID: "3", Filename: "gone.png", ContentType: "image/png", URL: imgURL + "x", Size: 7},
			{ID: "4", Filename: "huge.png", ContentType: "image/png", URL: imgURL, Size: maxImage + 1},
		}}
	if err := b.onMessage(m); err != nil {
		t.Fatal(err)
	}
	got := fg.comments[41][0]
	if string(fg.uploads["1000/6000-1-my_shot_1_.png"]) != "PNGDATA" || len(fg.uploads) != 1 {
		t.Fatalf("uploads: %v", fg.uploads)
	}
	for _, want := range []string{"![my shot 1.png](https://raw.example/1000/6000-1-my_shot_1_.png)", "`log.txt` ([on Discord]", "`gone.png` ([on Discord]", "`huge.png` ([on Discord]"} {
		if !strings.Contains(got, want) {
			t.Errorf("comment lacks %q:\n%s", want, got)
		}
	}
	b.files = ""
	if b.onMessage(&discordgo.Message{ID: "6001", ChannelID: "1000", Author: m.Author, Attachments: m.Attachments[:1]}); len(fg.uploads) != 1 {
		t.Fatal("without a files repository, images stay links")
	}
}
