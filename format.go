package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// marker ends every comment the bridge writes on GitHub, so the poll never sends it back to Discord.
const marker = "<!-- discord-bridge -->"

// defuse keeps text written on Discord from pinging GitHub users: a zero-width space after each @.
func defuse(s string) string { return strings.ReplaceAll(s, "@", "@​") }

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func author(m *discordgo.Message) string {
	if m.Member != nil && m.Member.Nick != "" {
		return m.Member.Nick
	}
	if m.Author == nil {
		return "someone"
	}
	return m.Author.DisplayName()
}

func messageURL(guild, channel, id string) string {
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guild, channel, id)
}

// attach turns one attachment into the markdown GitHub shows.
type attach func(a *discordgo.MessageAttachment) string

// fileLink names a file and sends the reader to the message on Discord: Discord's own file links expire.
func fileLink(a *discordgo.MessageAttachment, url string) string {
	return fmt.Sprintf("📎 `%s` ([on Discord](%s))", strings.ReplaceAll(a.Filename, "`", ""), url)
}

// text is the message as GitHub will show it.
func text(m *discordgo.Message, att attach) string {
	var b strings.Builder
	b.WriteString(defuse(m.ContentWithMentionsReplaced()))
	for _, a := range m.Attachments {
		b.WriteString("\n\n" + att(a))
	}
	return strings.TrimSpace(b.String())
}

func issueTitle(thread string) string { return cut(defuse(thread), 256) }

func issueBody(starter *discordgo.Message, threadURL string, att attach) string {
	who, body := "someone", "_The first message of this thread is no longer on Discord._"
	if starter != nil {
		who, body = defuse(author(starter)), text(starter, att)
	}
	return fmt.Sprintf("%s\n\n---\n_Brought over from the [ReCasaOS Discord](%s) by a moderator. Thread started by **%s**. "+
		"Replies here and on Discord are copied to each other._\n%s", body, threadURL, who, marker)
}

func commentBody(m *discordgo.Message, url string, att attach) string {
	return fmt.Sprintf("**%s** [on Discord](%s):\n\n%s\n%s", defuse(author(m)), url, text(m, att), marker)
}

var htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)

// discordText is a GitHub comment as the thread will show it, cut well under Discord's 2000 characters.
func discordText(c comment) string {
	body := strings.TrimSpace(htmlComment.ReplaceAllString(c.Body, ""))
	return fmt.Sprintf("**%s** on GitHub:\n%s\n<%s>", c.User.Login, cut(body, 1700), c.HTMLURL)
}

func noticeText(number int, url string) string {
	return fmt.Sprintf("This thread is now GitHub issue #%d: <%s>\n"+
		"From now on, what you write here is posted **publicly** on that issue, under your Discord name, "+
		"and replies from GitHub show up here.", number, url)
}

func closedText(number int, url string) string {
	return fmt.Sprintf("GitHub issue #%d was closed: <%s>\nThis thread is archived. Write in it if something is still wrong.", number, url)
}
