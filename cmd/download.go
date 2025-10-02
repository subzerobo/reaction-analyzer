package cmd

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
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
	startURL string
	outFile  string
	sleepDur time.Duration
)

func init() {
	downloadCmd.Flags().StringVar(&startURL, "start", "https://www.internetconsultatie.nl/naturalisatietermijn/reacties", "start URL for reactions list")
	downloadCmd.Flags().StringVar(&outFile, "out", "reactions.json", "output JSON path")
	downloadCmd.Flags().DurationVar(&sleepDur, "sleep", 500*time.Millisecond, "polite delay between pages")
	rootCmd.AddCommand(downloadCmd)
}

var downloadCmd = &cobra.Command{
	Use:   "download",
	Short: "Download all reactions and save to JSON",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runDownload(startURL, outFile, sleepDur)
	},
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

func parseListPage(client *http.Client, pageURL string) (reactions []Reaction, nextPageURL string, err error) {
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

		reactions = append(reactions, Reaction{
			Title:  title,
			Author: title,
			Place:  place,
			Date:   date,
			URL:    resolveURL(pageURL, href),
		})
	})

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

	return reactions, nextPageURL, nil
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

func runDownload(startURL, outPath string, sleep time.Duration) error {
	client := &http.Client{Timeout: 25 * time.Second}
	all := make([]Reaction, 0)
	next := startURL
	page := 1

	for next != "" {
		log.Printf("Fetching page %d: %s", page, next)
		reactions, nextPage, err := parseListPage(client, next)
		if err != nil {
			return fmt.Errorf("parse page %d: %w", page, err)
		}
		for i := range reactions {
			if reactions[i].URL != "" {
				txt, err := fetchFullText(client, reactions[i].URL)
				if err != nil {
					log.Printf("warning: full text %s: %v", reactions[i].URL, err)
				} else {
					reactions[i].FullText = txt
				}
			}
		}
		all = append(all, reactions...)
		if nextPage == "" || nextPage == next {
			break
		}
		next = nextPage
		page++
		if sleep > 0 {
			time.Sleep(sleep)
		}
	}

	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(all); err != nil {
		return err
	}
	log.Printf("Saved %d reactions to %s", len(all), outPath)
	return nil
}
