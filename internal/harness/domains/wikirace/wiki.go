package wikirace

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Section is one section of an article: its heading ("Lead" for the text
// before the first) and its links in order.
type Section struct {
	Name  string   `json:"name"`
	Links []string `json:"links"`
}

// Article is an article as the race sees it.
type Article struct {
	Title    string
	Sections []Section
}

// Wiki is where a race reads Wikipedia.
type Wiki interface {
	Article(ctx context.Context, title string) (Article, error)
	Summary(ctx context.Context, title string) (title2, summary string, err error)
}

// WikiError is Wikipedia not giving an article.
type WikiError struct{ Msg string }

func (e *WikiError) Error() string { return e.Msg }

var (
	notArticles    = regexp.MustCompile(`(?i)^(File|Image|Media|Help|Special|Category|Wikipedia|WP|Template|Template talk|Portal|Talk|Module|Draft|MediaWiki|User|User talk|Book|TimedText|Wikt|Wiktionary):`)
	sourceSections = regexp.MustCompile(`(?i)\b(references|citations|sources|bibliography|footnotes|works cited)\b|^(notes|further reading|external links)$`)
	heading        = regexp.MustCompile(`<div class="mw-heading mw-heading2">`)
	linkRE         = regexp.MustCompile(`<a\b[^>]*?\bhref="/wiki/([^"#?]+)`)
	h2RE           = regexp.MustCompile(`(?s)<h2[^>]*>(.*?)</h2>`)
	tagRE          = regexp.MustCompile(`<[^>]*>`)
)

const disambiguation = "(disambiguation)"

func plain(s string) string {
	return strings.TrimSpace(html.UnescapeString(tagRE.ReplaceAllString(s, "")))
}

func titleOf(href string) (string, bool) {
	t, err := url.PathUnescape(href)
	if err != nil {
		return "", false
	}
	t = strings.ReplaceAll(t, "_", " ")
	if notArticles.MatchString(t) || strings.HasSuffix(t, disambiguation) {
		return "", false
	}
	return t, true
}

// LinksIn are the article titles html links to, each once, in order.
func LinksIn(htmlText, self string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, m := range linkRE.FindAllStringSubmatch(htmlText, -1) {
		t, ok := titleOf(m[1])
		if ok && t != self && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// ArticleOf is an article's parsed HTML as sections of links, without the
// sections that list sources and those without links.
func ArticleOf(title, htmlText string) Article {
	parts := heading.Split(htmlText, -1)
	sections := []Section{{Name: "Lead", Links: LinksIn(parts[0], title)}}
	for _, p := range parts[1:] {
		name := ""
		if m := h2RE.FindStringSubmatch(p); m != nil {
			name = plain(m[1])
		}
		if !sourceSections.MatchString(name) {
			sections = append(sections, Section{Name: name, Links: LinksIn(p, title)})
		}
	}
	kept := []Section{}
	for _, s := range sections {
		if len(s.Links) > 0 {
			kept = append(kept, s)
		}
	}
	return Article{Title: title, Sections: kept}
}

// API is English Wikipedia's API.
const API = "https://en.wikipedia.org/w/api.php"

// Agent names the client, as Wikipedia asks; it says nothing of who runs it.
const Agent = "decision-harness-wikirace/0.2"

// Wikipedia reads English Wikipedia through its API.
type Wikipedia struct {
	Client *http.Client
	// Base is the API's URL; API when "".
	Base string
}

func (w *Wikipedia) call(ctx context.Context, params url.Values, v any) error {
	params.Set("redirects", "1")
	params.Set("format", "json")
	params.Set("formatversion", "2")
	base := w.Base
	if base == "" {
		base = API
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", Agent)
	c := w.Client
	if c == nil {
		c = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		what := params.Get("page")
		if what == "" {
			what = params.Get("titles")
		}
		return &WikiError{fmt.Sprintf("Wikipedia answered %d for %s", resp.StatusCode, what)}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// Article reads an article's links.
func (w *Wikipedia) Article(ctx context.Context, title string) (Article, error) {
	var body struct {
		Parse *struct {
			Title string `json:"title"`
			Text  string `json:"text"`
		} `json:"parse"`
		Error *struct {
			Info string `json:"info"`
		} `json:"error"`
	}
	if err := w.call(ctx, url.Values{"action": {"parse"}, "page": {title}, "prop": {"text"}}, &body); err != nil {
		return Article{}, err
	}
	if body.Error != nil || body.Parse == nil {
		info := "no page"
		if body.Error != nil {
			info = body.Error.Info
		}
		return Article{}, &WikiError{fmt.Sprintf("Wikipedia has no article %q: %s", title, info)}
	}
	return ArticleOf(body.Parse.Title, body.Parse.Text), nil
}

// Summary is an article's title after redirects and its first sentences.
func (w *Wikipedia) Summary(ctx context.Context, title string) (string, string, error) {
	var body struct {
		Query struct {
			Pages []struct {
				Title   string `json:"title"`
				Missing bool   `json:"missing"`
				Extract string `json:"extract"`
			} `json:"pages"`
		} `json:"query"`
	}
	p := url.Values{"action": {"query"}, "titles": {title}, "prop": {"extracts"}, "exintro": {"1"}, "explaintext": {"1"}, "exsentences": {"2"}}
	if err := w.call(ctx, p, &body); err != nil {
		return "", "", err
	}
	if len(body.Query.Pages) == 0 || body.Query.Pages[0].Missing {
		return "", "", &WikiError{fmt.Sprintf("Wikipedia has no article %q", title)}
	}
	pg := body.Query.Pages[0]
	return pg.Title, pg.Extract, nil
}
