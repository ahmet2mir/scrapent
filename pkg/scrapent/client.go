package scrapent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/log"
)

const userAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:142.0) Gecko/20100101 Firefox/142.0"

// sessionCookie is the entcore session cookie.
const sessionCookie = "oneSessionId"

// Authentication methods accepted by AuthOptions.Method.
const (
	AuthENT        = "ent"
	AuthEduConnect = "educonnect"
)

// AuthOptions describes how to obtain an ENT session.
type AuthOptions struct {
	Domain   string
	Method   string // AuthENT (default) or AuthEduConnect
	Login    string
	Password string

	// EduConnectURL overrides the EduConnect entry point discovered from the
	// ENT identity-provider choice page.
	EduConnectURL string

	// Session is a oneSessionId value copied from a browser. When set, no
	// login is attempted.
	Session string

	// SessionFile caches the session cookies between runs. Empty disables
	// the cache.
	SessionFile string
}

// Client is an authenticated ENT (entcore) HTTP client.
type Client struct {
	httpClient *http.Client
	domain     string
	log        *log.Logger

	// imageIssues collects images that could not be fetched at full size,
	// reported at the end of Scrape.
	imageIssues []string
}

// DefaultSessionFile is where the session for domain is cached by default.
func DefaultSessionFile(domain string) string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "scrapent", domain+".session.json")
}

// NewClient returns a client carrying a valid ENT session. It reuses, in this
// order: an explicit session cookie, a cached session, or a fresh login.
func NewClient(opts AuthOptions, logger *log.Logger) (*Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}

	// Never follow redirects on ENT requests: entcore sets the session cookie
	// on the 302 answering a login, and an expired session shows up as a 302
	// to the login page rather than as an error status.
	httpClient := &http.Client{
		Timeout: 30 * time.Second,
		Jar:     jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	c := &Client{httpClient: httpClient, domain: opts.Domain, log: logger}

	if opts.Session != "" {
		c.setCookies([]*http.Cookie{{Name: sessionCookie, Value: opts.Session}})
		if !c.sessionValid() {
			return nil, errors.New("the provided session is not valid (expired or wrong domain)")
		}
		logger.Debug("Using provided session", "domain", opts.Domain)
		c.saveSession(opts.SessionFile)
		return c, nil
	}

	if c.loadSession(opts.SessionFile) {
		if c.sessionValid() {
			logger.Debug("Reusing cached session", "file", opts.SessionFile)
			return c, nil
		}
		logger.Debug("Cached session expired, logging in again", "file", opts.SessionFile)
		jar, _ = cookiejar.New(nil)
		httpClient.Jar = jar
	}

	if opts.Login == "" || opts.Password == "" {
		return nil, errors.New("login and password are required (or provide a session)")
	}

	switch opts.Method {
	case "", AuthENT:
		err = c.loginENT(opts.Login, opts.Password)
	case AuthEduConnect:
		err = c.loginEduConnect(opts.Login, opts.Password, opts.EduConnectURL)
	default:
		err = fmt.Errorf("unknown auth method %q (expected %q or %q)", opts.Method, AuthENT, AuthEduConnect)
	}
	if err != nil {
		return nil, err
	}

	logger.Debug("Authenticated", "domain", opts.Domain, "method", opts.Method)
	c.saveSession(opts.SessionFile)
	return c, nil
}

func (c *Client) baseURL() *url.URL {
	return &url.URL{Scheme: "https", Host: c.domain, Path: "/"}
}

func (c *Client) setCookies(cookies []*http.Cookie) {
	for _, ck := range cookies {
		ck.Path = "/"
	}
	c.httpClient.Jar.SetCookies(c.baseURL(), cookies)
}

func (c *Client) hasSessionCookie() bool {
	for _, ck := range c.httpClient.Jar.Cookies(c.baseURL()) {
		if ck.Name == sessionCookie {
			return true
		}
	}
	return false
}

// sessionValid reports whether the current cookies grant access to the ENT.
func (c *Client) sessionValid() bool {
	req, err := http.NewRequest("GET", fmt.Sprintf("https://%s/auth/oauth2/userinfo", c.domain), nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.log.Debug("Session check failed", "err", err)
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK
}

type savedCookie struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (c *Client) loadSession(path string) bool {
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var saved []savedCookie
	if err := json.Unmarshal(data, &saved); err != nil {
		c.log.Warn("Ignoring unreadable session file", "file", path, "err", err)
		return false
	}
	cookies := make([]*http.Cookie, 0, len(saved))
	for _, s := range saved {
		cookies = append(cookies, &http.Cookie{Name: s.Name, Value: s.Value})
	}
	c.setCookies(cookies)
	return c.hasSessionCookie()
}

func (c *Client) saveSession(path string) {
	if path == "" {
		return
	}
	var saved []savedCookie
	for _, ck := range c.httpClient.Jar.Cookies(c.baseURL()) {
		saved = append(saved, savedCookie{Name: ck.Name, Value: ck.Value})
	}
	data, err := json.MarshalIndent(saved, "", "  ")
	if err == nil {
		if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
			err = os.WriteFile(path, data, 0o600)
		}
	}
	if err != nil {
		c.log.Warn("Unable to cache session", "file", path, "err", err)
		return
	}
	c.log.Debug("Session cached", "file", path)
}

// loginENT authenticates with the ENT's own login form (local accounts).
func (c *Client) loginENT(login, password string) error {
	data := url.Values{}
	data.Set("email", login)
	data.Set("password", password)
	data.Set("callBack", fmt.Sprintf("https://%s/timeline/timeline", c.domain))
	data.Set("details", "")
	data.Set("rememberMe", "true")

	req, err := http.NewRequest("POST", fmt.Sprintf("https://%s/auth/login", c.domain), strings.NewReader(data.Encode()))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", fmt.Sprintf("https://%s", c.domain))
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json,text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Referer", fmt.Sprintf("https://%s/auth/login?callBack=https%%3A%%2F%%2F%s%%2F", c.domain, c.domain))

	c.log.Debug("Authenticating with ENT login", "domain", c.domain)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if c.hasSessionCookie() {
		return nil
	}
	body, _ := io.ReadAll(resp.Body)
	return fmt.Errorf("unable to login, got status %d: %s", resp.StatusCode, string(body))
}
