// Command discord-bridge links threads of the ReCasaOS Discord #help forum to GitHub issues.
// A moderator puts the "GitHub" tag on a thread: the bridge opens an issue from its first message,
// then copies later messages to the issue and the issue's comments back to the thread.
package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func must(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("%s is not set", name)
	}
	return v
}

func main() {
	gh := &gitHub{api: "https://api.github.com", repo: env("GITHUB_REPO", "ReCasaOS/CasaOS"), http: &http.Client{Timeout: 30 * time.Second}}
	if keyFile := os.Getenv("GITHUB_APP_KEY_FILE"); keyFile != "" {
		pemBytes, err := os.ReadFile(keyFile)
		if err != nil {
			log.Fatal(err)
		}
		if gh.key, err = parseKey(pemBytes); err != nil {
			log.Fatal(err)
		}
		gh.appID = must("GITHUB_APP_ID")
	} else {
		gh.token = must("GITHUB_TOKEN") // without an App, comments are posted as the token's owner
	}
	if _, err := gh.auth(); err != nil {
		log.Fatal(err)
	}

	st, err := loadState(env("STATE_FILE", "/data/state.json"))
	if err != nil {
		log.Fatal(err)
	}
	poll, err := time.ParseDuration(env("POLL_EVERY", "60s"))
	if err != nil {
		log.Fatal(err)
	}

	dg, err := discordgo.New("Bot " + must("DISCORD_TOKEN"))
	if err != nil {
		log.Fatal(err)
	}
	dg.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent

	forum := must("DISCORD_FORUM_ID")
	tag, err := findTag(dg, forum, env("DISCORD_TAG", "GitHub"))
	if err != nil {
		log.Fatal(err)
	}
	files := env("GITHUB_FILES_REPO", "ReCasaOS/discord-files")
	if files == "-" {
		files = ""
	}
	b := &bridge{dc: dg, gh: gh, st: st, forum: forum, tag: tag, files: files, wait: time.Sleep,
		followers: strings.Fields(strings.ReplaceAll(os.Getenv("DISCORD_FOLLOWERS"), ",", " "))}

	// discordgo calls handlers concurrently: one queue and one worker keep issues from being opened
	// twice and comments in order.
	work := make(chan func() error, 256)
	dg.AddHandler(func(_ *discordgo.Session, e *discordgo.ThreadCreate) {
		ch, isNew := e.Channel, e.NewlyCreated // also fires when the bot is added to an old thread
		work <- func() error {
			if isNew {
				b.follow(ch)
			}
			return b.onThread(ch, true)
		}
	})
	dg.AddHandler(func(_ *discordgo.Session, e *discordgo.ThreadUpdate) {
		ch := e.Channel
		work <- func() error { return b.onThread(ch, false) }
	})
	dg.AddHandler(func(_ *discordgo.Session, e *discordgo.MessageCreate) {
		m := e.Message
		// shortcut: messages sent while the bridge is down are not caught up; store each thread's last message ID if that matters.
		work <- func() error { return b.onMessage(m) }
	})
	if err := dg.Open(); err != nil {
		log.Fatal(err)
	}
	defer dg.Close()
	log.Printf("bridging forum %s (tag %s) with %s", forum, tag, gh.repo)

	go func() {
		work <- b.poll
		for range time.Tick(poll) {
			work <- b.poll
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	for {
		select {
		case f := <-work:
			if err := f(); err != nil {
				log.Print(err)
			}
		case <-stop:
			return
		}
	}
}

// findTag resolves the tag by its name, so the only ID to copy by hand is the forum's.
func findTag(dg *discordgo.Session, forum, name string) (string, error) {
	ch, err := dg.Channel(forum)
	if err != nil {
		return "", fmt.Errorf("forum %s: %w", forum, err)
	}
	for _, t := range ch.AvailableTags {
		if strings.EqualFold(t.Name, name) {
			return t.ID, nil
		}
	}
	return "", fmt.Errorf("forum %s has no tag named %q", forum, name)
}
