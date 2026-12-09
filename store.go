package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// link ties one Discord thread to one GitHub issue.
type link struct {
	Issue  int    `json:"issue"`
	URL    string `json:"url"`
	Notice string `json:"notice"` // the bot's "this is now public" message: only later messages go to GitHub
	Closed bool   `json:"closed,omitempty"`
}

type state struct {
	Threads map[string]*link `json:"threads"`

	// Cursors into GitHub, advanced only once what they cover reached Discord.
	CommentsSince string `json:"comments_since"`
	LastComment   int64  `json:"last_comment"` // comment IDs only grow: anything at or below was handled
	ClosedSince   string `json:"closed_since"`

	path string
}

func loadState(path string) (*state, error) {
	st := &state{Threads: map[string]*link{}, path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, err
	}
	if st.Threads == nil {
		st.Threads = map[string]*link{}
	}
	return st, nil
}

// save writes a temporary file and renames it over the old one, so a crash never leaves half a file:
// losing the thread-to-issue table would make the bot open the same issues again.
func (st *state) save() error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(st.path), ".state-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), st.path)
}
