package cmd

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/spf13/cobra"
)

type Reaction struct {
	Title    string `json:"title,omitempty"`
	Author   string `json:"author,omitempty"`
	Place    string `json:"place,omitempty"`
	Date     string `json:"date,omitempty"`
	URL      string `json:"url,omitempty"`
	FullText string `json:"full_text"`
}

var (
	startURL      string
	sleepDur      time.Duration
	workdir       string
	existingPath  string
	stopWhenKnown bool
	maxPages      int
)

func CreateDownloadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "download",
		Short: "Download reactions (incremental) and save to JSON",
		RunE: func(cmd *cobra.Command, args []string) error {
			outFile := filepath.Join(workdir, "reactions.json")
			if err := os.MkdirAll(workdir, 0o755); err != nil {
				return err
			}
			return runDownloadIncremental(startURL, existingPath, outFile, sleepDur, stopWhenKnown, maxPages)
		},
	}

	cmd.Flags().StringVar(&startURL, "start",
		"https://www.internetconsultatie.nl/naturalisatietermijn/reacties",
		"start URL for reactions list")

	cmd.Flags().DurationVar(&sleepDur, "sleep", 200*time.Millisecond, "polite delay between pages")
	cmd.Flags().StringVar(&workdir, "workdir", "data/releases/local", "directory to write outputs")
	cmd.Flags().StringVar(&existingPath, "existing", "data/current/reactions.json", "path to current (already downloaded) reactions.json")
	cmd.Flags().BoolVar(&stopWhenKnown, "stop-when-known", true, "stop paging when a page adds no new items")
	cmd.Flags().IntVar(&maxPages, "max-pages", 0, "optional hard limit on number of list pages to crawl (0 = no limit)")

	return cmd
}

func fetchDocument(client *http.Client, pageURL string) (*goquery.Document, error) {
	req, _ := http.NewRequest("GET", pageURL, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Go-scraper/1.0)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("status %d fetching %s", resp.StatusCode, pageURL)
	}
	return goquery.NewDocumentFromReader(resp.Body)
}

func resolveURL(base, href string) string {
	u, err := url.Parse(href)
	if err != nil {
		return href
	}
	if u.IsAbs() {
		return u.String()
	}
	baseu, _ := url.Parse(base)
	return baseu.ResolveReference(u).String()
}

func parseListPage(client *http.Client, pageURL string) (items []Reaction, nextPageURL string, err error) {
	doc, err := fetchDocument(client, pageURL)
	if err != nil {
		return nil, "", err
	}

	doc.Find("div.result--list ul > li").Each(func(i int, s *goquery.Selection) {
		a := s.Find("a").First()
		p := s.Find("p").First()

		title := strings.TrimSpace(a.Text())
		href, _ := a.Attr("href")
		meta := strings.TrimSpace(p.Text())

		place := ""
		date := ""
		if meta != "" {
			parts := strings.Split(meta, "|")
			if len(parts) >= 1 {
				place = strings.TrimSpace(parts[0])
			}
			if len(parts) >= 2 {
				date = strings.TrimSpace(parts[1])
			}
		}

		items = append(items, Reaction{
			Title:  title,
			Author: title,
			Place:  place,
			Date:   date,
			URL:    resolveURL(pageURL, href),
		})
	})

	// Find "next" page by locating the entry after the active page in the pagination list.
	nextPageURL = ""
	doc.Find("div.pagination__index ul").EachWithBreak(func(_ int, ul *goquery.Selection) bool {
		foundActive := false
		ul.Children().EachWithBreak(func(_ int, li *goquery.Selection) bool {
			if li.HasClass("active") {
				foundActive = true
				return true
			}
			if foundActive {
				if a := li.Find("a"); a.Length() > 0 {
					if href, ok := a.Attr("href"); ok && href != "" {
						nextPageURL = resolveURL(pageURL, href)
					}
				}
				return false
			}
			return true
		})
		return false
	})

	return items, nextPageURL, nil
}

func fetchFullText(client *http.Client, reactionURL string) (string, error) {
	doc, err := fetchDocument(client, reactionURL)
	if err != nil {
		return "", err
	}

	var out []string
	doc.Find("#content blockquote").Each(func(_ int, bq *goquery.Selection) {
		htmlStr, err := bq.Html()
		if err != nil || strings.TrimSpace(htmlStr) == "" {
			t := strings.TrimSpace(bq.Text())
			if t != "" {
				out = append(out, t)
			}
			return
		}
		htmlStr = strings.ReplaceAll(htmlStr, "<br>", "\n")
		htmlStr = strings.ReplaceAll(htmlStr, "<br/>", "\n")
		htmlStr = strings.ReplaceAll(htmlStr, "<br />", "\n")
		htmlStr = strings.ReplaceAll(htmlStr, "</p>", "\n")
		htmlStr = strings.ReplaceAll(htmlStr, "</div>", "\n")
		htmlStr = strings.ReplaceAll(htmlStr, "</li>", "\n")

		noTags := regexp.MustCompile(`(?s)<[^>]+>`).ReplaceAllString(htmlStr, "")
		plain := html.UnescapeString(strings.ReplaceAll(noTags, "\u00A0", " "))
		plain = strings.TrimSpace(regexp.MustCompile(`\n{3,}`).ReplaceAllString(plain, "\n\n"))
		if plain != "" {
			out = append(out, plain)
		}
	})

	return strings.TrimSpace(strings.Join(out, "\n\n")), nil
}

func loadExisting(path string) ([]Reaction, map[string]Reaction, map[string]struct{}) {
	var existing []Reaction
	known := make(map[string]struct{})
	byURL := make(map[string]Reaction)

	b, err := os.ReadFile(path)
	if err != nil {
		log.Printf("info: no existing dataset at %s (fresh run): %v", path, err)
		return nil, byURL, known
	}
	if err := json.Unmarshal(b, &existing); err != nil {
		log.Printf("warning: failed to parse existing dataset %s: %v", path, err)
		return nil, byURL, known
	}
	for _, r := range existing {
		if r.URL == "" {
			continue
		}
		known[r.URL] = struct{}{}
		byURL[r.URL] = r
	}
	log.Printf("Loaded %d existing reactions from %s", len(existing), path)
	return existing, byURL, known
}

// dedupAndMergePrependNew merges by URL (preferring freshly scraped records),
// then returns a slice where NEW items come first (in discovery order),
// followed by the existing items in their original order (skipping ones already added).
func dedupAndMergePrependNew(existingList []Reaction, existingByURL map[string]Reaction, newly []Reaction) []Reaction {
	// Apply "fresh beats old" for any overlaps.
	for _, r := range newly {
		if r.URL == "" {
			continue
		}
		existingByURL[r.URL] = r
	}

	// Build a set for quick lookup of new URLs.
	newSet := make(map[string]struct{}, len(newly))
	for _, r := range newly {
		if r.URL != "" {
			newSet[r.URL] = struct{}{}
		}
	}

	out := make([]Reaction, 0, len(existingByURL))

	// 1) Prepend newly discovered, in the order we found them this run.
	for _, r := range newly {
		if r.URL == "" {
			continue
		}
		// Use the merged version from existingByURL (so fields from fresh scrape are kept).
		out = append(out, existingByURL[r.URL])
	}

	// 2) Append prior items in their original order, skipping anything already added.
	for _, r := range existingList {
		if r.URL == "" {
			continue
		}
		if _, isNew := newSet[r.URL]; isNew {
			continue
		}
		// Use the possibly-updated record stored in existingByURL (keeps any fresh fields).
		out = append(out, existingByURL[r.URL])
	}

	return out
}

func runDownloadIncremental(listStart, existingJSON, outJSON string, sleep time.Duration, stopWhenKnown bool, maxPages int) error {
	client := &http.Client{Timeout: 25 * time.Second}

	existingList, existingByURL, known := loadExisting(existingJSON)
	newOnThisRun := make([]Reaction, 0, 64)

	next := listStart
	page := 1
	for next != "" {
		if maxPages > 0 && page > maxPages {
			log.Printf("Reached max pages limit (%d)", maxPages)
			break
		}
		log.Printf("Fetching list page %d: %s", page, next)

		items, nextPage, err := parseListPage(client, next)
		if err != nil {
			return fmt.Errorf("parse page %d: %w", page, err)
		}

		addedThisPage := 0
		for i := range items {
			u := strings.TrimSpace(items[i].URL)
			if u == "" {
				continue
			}
			if _, ok := known[u]; ok {
				// already have it → keep existing record; no fetch
				continue
			}
			// new item → fetch full text
			txt, err := fetchFullText(client, u)
			if err != nil {
				log.Printf("warning: full text %s: %v", u, err)
				// still keep the shell record without full_text so we don't miss the URL
			}
			items[i].FullText = txt
			newOnThisRun = append(newOnThisRun, items[i])
			known[u] = struct{}{}
			addedThisPage++
			if sleep > 0 {
				time.Sleep(sleep)
			}
		}

		log.Printf("Page %d: %d new / %d total listed", page, addedThisPage, len(items))
		if stopWhenKnown && addedThisPage == 0 {
			log.Printf("No new items on page %d; stopping (stop-when-known=true).", page)
			break
		}

		if nextPage == "" || nextPage == next {
			break
		}
		next = nextPage
		page++
	}

	// IMPORTANT: New items go to the TOP.
	merged := dedupAndMergePrependNew(existingList, existingByURL, newOnThisRun)

	if err := os.MkdirAll(filepath.Dir(outJSON), 0o755); err != nil {
		return err
	}
	f, err := os.Create(outJSON)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(merged); err != nil {
		return err
	}
	log.Printf("Saved merged dataset with %d reactions to %s (new this run: %d). New items are at the TOP.",
		len(merged), outJSON, len(newOnThisRun))
	return nil
}
