package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"time"
)

// gitHub talks to the REST API as a GitHub App installation, or with a plain token when no App is set.
type gitHub struct {
	api   string // https://api.github.com, or a test server
	repo  string // owner/name
	appID string
	key   *rsa.PrivateKey
	http  *http.Client

	token   string
	expires time.Time // zero for a plain token: it never needs renewing here
}

type issue struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	Updated string `json:"updated_at"`
}

type comment struct {
	ID       int64  `json:"id"`
	Body     string `json:"body"`
	HTMLURL  string `json:"html_url"`
	IssueURL string `json:"issue_url"`
	Created  string `json:"created_at"`
	User     struct {
		Login string `json:"login"`
	} `json:"user"`
}

// issueNumber reads the number at the end of a comment's issue_url.
func (c comment) issueNumber() int {
	n, _ := strconv.Atoi(path.Base(c.IssueURL))
	return n
}

func parseKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("no PEM block in the GitHub App key")
	}
	// GitHub hands out PKCS#1 keys; PKCS#8 is accepted for keys converted by hand.
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("GitHub App key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("GitHub App key is not an RSA key")
	}
	return rk, nil
}

// appJWT is the short-lived token that proves we are the App, used only to get an installation token.
func appJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": appID})
	signed := head + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signed + "." + enc.EncodeToString(sig), nil
}

func (g *gitHub) auth() (string, error) {
	if g.key == nil || time.Until(g.expires) > 5*time.Minute {
		return g.token, nil
	}
	jwt, err := appJWT(g.appID, g.key, time.Now())
	if err != nil {
		return "", err
	}
	var inst struct {
		ID int64 `json:"id"`
	}
	if err := g.call("Bearer "+jwt, http.MethodGet, "/repos/"+g.repo+"/installation", nil, &inst); err != nil {
		return "", fmt.Errorf("the GitHub App is not installed on %s: %w", g.repo, err)
	}
	var tok struct {
		Token   string    `json:"token"`
		Expires time.Time `json:"expires_at"`
	}
	if err := g.call("Bearer "+jwt, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", inst.ID), nil, &tok); err != nil {
		return "", err
	}
	g.token, g.expires = tok.Token, tok.Expires
	return g.token, nil
}

func (g *gitHub) do(method, path string, in, out any) error {
	tok, err := g.auth()
	if err != nil {
		return err
	}
	return g.call("Bearer "+tok, method, path, in, out)
}

func (g *gitHub) call(authz, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, g.api+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authz)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "recasaos-discord-bridge")
	res, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("%s %s: %s %s", method, path, res.Status, msg)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (g *gitHub) createIssue(title, body string) (issue, error) {
	var is issue
	err := g.do(http.MethodPost, "/repos/"+g.repo+"/issues", map[string]string{"title": title, "body": body}, &is)
	return is, err
}

func (g *gitHub) addComment(number int, body string) error {
	return g.do(http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", g.repo, number), map[string]string{"body": body}, nil)
}

// upload fetches a file (a Discord attachment, its link still fresh) and commits it to repo at path.
// It returns the file's raw address, which GitHub shows in an issue.
func (g *gitHub) upload(repo, path, from string, max int64) (string, error) {
	res, err := g.http.Get(from)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download: %s", res.Status)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > max {
		return "", errors.New("file too large")
	}
	var out struct {
		Content struct {
			DownloadURL string `json:"download_url"`
		} `json:"content"`
	}
	in := map[string]string{"message": "Add " + path, "content": base64.StdEncoding.EncodeToString(data)}
	if err := g.do(http.MethodPut, "/repos/"+repo+"/contents/"+path, in, &out); err != nil {
		return "", err
	}
	return out.Content.DownloadURL, nil
}

// commentsSince lists the repository's issue and pull request comments updated since t, oldest first.
// shortcut: one page of 100 per poll, enough for a minute of this repository; page through if it ever is not.
func (g *gitHub) commentsSince(t string) ([]comment, error) {
	var cs []comment
	err := g.do(http.MethodGet, "/repos/"+g.repo+"/issues/comments?sort=created&direction=asc&per_page=100&since="+url.QueryEscape(t), nil, &cs)
	return cs, err
}

// closedSince lists issues (and pull requests) closed and updated since t, oldest update first.
func (g *gitHub) closedSince(t string) ([]issue, error) {
	var is []issue
	err := g.do(http.MethodGet, "/repos/"+g.repo+"/issues?state=closed&sort=updated&direction=asc&per_page=100&since="+url.QueryEscape(t), nil, &is)
	return is, err
}
