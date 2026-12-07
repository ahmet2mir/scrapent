package scrapent

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// loginEduConnect authenticates through ÉduConnect, the national identity
// provider for parents and pupils. The flow is IdP-initiated SAML:
//
//  1. open the ÉduConnect entry point configured for this ENT;
//  2. pass the Shibboleth local-storage probe page;
//  3. post the username/password form;
//  4. relay the SAMLResponse auto-submit form to the ENT, which answers with
//     the oneSessionId cookie.
func (c *Client) loginEduConnect(login, password, entryURL string) error {
	if entryURL == "" {
		var err error
		if entryURL, err = c.discoverEduConnectURL(); err != nil {
			return fmt.Errorf("%w; pass the ÉduConnect URL explicitly with --educonnect-url", err)
		}
	}
	c.log.Debug("Authenticating with ÉduConnect", "url", entryURL)

	// ÉduConnect steps are redirect-chained; follow them with a client that
	// shares the cookie jar. The final hop to the ENT uses c.httpClient so the
	// session cookie set on its 302 is kept.
	idp := &http.Client{Timeout: c.httpClient.Timeout, Jar: c.httpClient.Jar}

	resp, err := doGet(idp, entryURL)
	if err != nil {
		return err
	}
	credentialsSent := false

	for step := 0; step < 10; step++ {
		pageURL := resp.Request.URL
		forms, title, err := parseForms(resp)
		if err != nil {
			return err
		}

		var next *htmlForm
		values := url.Values{}

		switch {
		case findForm(forms, "SAMLResponse") != nil:
			f := findForm(forms, "SAMLResponse")
			target, err := pageURL.Parse(f.action)
			if err != nil {
				return err
			}
			r, err := postForm(c.httpClient, target.String(), f.values())
			if err != nil {
				return err
			}
			_ = r.Body.Close()
			if !c.hasSessionCookie() {
				return fmt.Errorf("ENT rejected the ÉduConnect assertion (status %d at %s)", r.StatusCode, target)
			}
			return nil

		case findForm(forms, "j_username") != nil:
			f := findForm(forms, "j_username")
			if f.has("captchaFormulaireExtInput") || f.has("captchetat-uuid") {
				return errors.New("ÉduConnect asks for a captcha; log in with a browser and pass the oneSessionId cookie with --session")
			}
			if credentialsSent {
				return errors.New("ÉduConnect rejected the credentials (check login/password)")
			}
			next, values = f, f.values()
			values.Set("j_username", login)
			values.Set("j_password", password)
			values.Set("_eventId_proceed", "")
			credentialsSent = true

		case findForm(forms, "shib_idp_ls_supported") != nil:
			// Local-storage probe normally submitted by JavaScript.
			f := findForm(forms, "shib_idp_ls_supported")
			next, values = f, f.values()
			values.Set("shib_idp_ls_supported", "false")
			values.Set("_eventId_proceed", "")

		default:
			return fmt.Errorf("unexpected ÉduConnect page %q at %s", title, pageURL)
		}

		target, err := pageURL.Parse(next.action)
		if err != nil {
			return err
		}
		if resp, err = postForm(idp, target.String(), values); err != nil {
			return err
		}
	}
	return errors.New("ÉduConnect login did not complete")
}

var (
	reWayfMain   = regexp.MustCompile(`/auth/public/wayfv2/main-[\w-]+\.js`)
	reWayfChunk  = regexp.MustCompile(`Wayf-[\w-]+\.js`)
	reEduConnect = regexp.MustCompile(`^https://educonnect\.education\.gouv\.fr/`)
	reAcs        = regexp.MustCompile(`acs:("[^"]*"|[\w$]+)`)
)

// discoverEduConnectURL reads the ENT identity-provider choice page (WAYF)
// configuration and returns the ÉduConnect entry point configured for the
// domain (the one behind the "parent" / "pupil" buttons).
func (c *Client) discoverEduConnectURL() (string, error) {
	idp := &http.Client{Timeout: c.httpClient.Timeout}
	base := fmt.Sprintf("https://%s", c.domain)

	page, err := fetchText(idp, base+"/auth/saml/wayf")
	if err != nil {
		return "", err
	}
	mainJS := reWayfMain.FindString(page)
	if mainJS == "" {
		return "", errors.New("unable to find the ENT identity-provider page script")
	}
	main, err := fetchText(idp, base+mainJS)
	if err != nil {
		return "", err
	}
	chunk := reWayfChunk.FindString(main)
	if chunk == "" {
		return "", errors.New("unable to find the ENT identity-provider configuration")
	}
	js, err := fetchText(idp, base+"/auth/public/wayfv2/"+chunk)
	if err != nil {
		return "", err
	}
	return findEduConnectURL(js, c.domain)
}

// findEduConnectURL extracts the ÉduConnect URL for domain from the minified
// WAYF bundle, where each domain maps to a {providers:[...]} object whose
// "acs" entries are either string literals or references to string constants.
func findEduConnectURL(js, domain string) (string, error) {
	reDomain := regexp.MustCompile(`"` + regexp.QuoteMeta(domain) + `":([\w$]+)`)
	m := reDomain.FindStringSubmatch(js)
	if m == nil {
		return "", fmt.Errorf("domain %s not found in the ENT identity-provider configuration", domain)
	}

	reDef := regexp.MustCompile(`(?:^|[^\w$])` + regexp.QuoteMeta(m[1]) + `=\{`)
	loc := reDef.FindStringIndex(js)
	if loc == nil {
		return "", fmt.Errorf("configuration for %s not found", domain)
	}
	conf := balancedBraces(js[loc[1]-1:])

	for _, acs := range reAcs.FindAllStringSubmatch(conf, -1) {
		v := acs[1]
		if strings.HasPrefix(v, `"`) {
			v = strings.Trim(v, `"`)
		} else {
			reConst := regexp.MustCompile(`(?:^|[^\w$])` + regexp.QuoteMeta(v) + `="([^"]*)"`)
			cm := reConst.FindStringSubmatch(js)
			if cm == nil {
				continue
			}
			v = cm[1]
		}
		if reEduConnect.MatchString(v) {
			return v, nil
		}
	}
	return "", fmt.Errorf("no ÉduConnect entry point configured for %s", domain)
}

// balancedBraces returns the prefix of s (which starts with '{') up to the
// matching closing brace, ignoring braces inside string literals.
func balancedBraces(s string) string {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case quote != 0:
			if ch == '\\' {
				i++
			} else if ch == quote {
				quote = 0
			}
		case ch == '"' || ch == '\'' || ch == '`':
			quote = ch
		case ch == '{':
			depth++
		case ch == '}':
			depth--
			if depth == 0 {
				return s[:i+1]
			}
		}
	}
	return s
}

type htmlForm struct {
	action string
	inputs [][2]string // name, value in document order
}

func (f *htmlForm) has(name string) bool {
	for _, in := range f.inputs {
		if in[0] == name {
			return true
		}
	}
	return false
}

func (f *htmlForm) values() url.Values {
	v := url.Values{}
	for _, in := range f.inputs {
		v.Set(in[0], in[1])
	}
	return v
}

func findForm(forms []*htmlForm, input string) *htmlForm {
	for _, f := range forms {
		if f.has(input) {
			return f
		}
	}
	return nil
}

// parseForms reads and closes resp, returning its forms (with their named
// <input> fields) and the page title.
func parseForms(resp *http.Response) ([]*htmlForm, string, error) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("ÉduConnect answered %d at %s", resp.StatusCode, resp.Request.URL)
	}
	doc, err := html.Parse(resp.Body)
	if err != nil {
		return nil, "", err
	}

	var forms []*htmlForm
	var title string
	var cur *htmlForm
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "title":
				if n.FirstChild != nil && title == "" {
					title = strings.TrimSpace(n.FirstChild.Data)
				}
			case "form":
				cur = &htmlForm{action: attr(n, "action")}
				forms = append(forms, cur)
				for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
					walk(ch)
				}
				cur = nil
				return
			case "input":
				if cur != nil && attr(n, "name") != "" && attr(n, "type") != "submit" {
					cur.inputs = append(cur.inputs, [2]string{attr(n, "name"), attr(n, "value")})
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)
	return forms, title, nil
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func doGet(client *http.Client, target string) (*http.Response, error) {
	req, err := http.NewRequest("GET", target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	return client.Do(req)
}

func postForm(client *http.Client, target string, values url.Values) (*http.Response, error) {
	req, err := http.NewRequest("POST", target, strings.NewReader(values.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	if u, err := url.Parse(target); err == nil {
		req.Header.Set("Origin", u.Scheme+"://"+u.Host)
	}
	return client.Do(req)
}

func fetchText(client *http.Client, target string) (string, error) {
	resp, err := doGet(client, target)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: status %d", target, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}
