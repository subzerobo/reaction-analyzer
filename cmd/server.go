// cmd/server.go
package cmd

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// Data root (can be a symlink). Default points to "data/current".
var (
	dataRoot    string
	LISTEN_ADDR = ":8080"
)

func init() { rootCmd.AddCommand(serverCmd) }

var serverCmd = &cobra.Command{
	Use:   "server",
	Short: "Serve a web dashboard for reaction analysis (Chart.js)",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runServer()
	},
}

func init() {
	serverCmd.Flags().StringVar(&dataRoot, "data-root", "data/current", "directory containing published data (files & report_sections)")
}

// --- Helpers to build absolute paths under dataRoot
func p(parts ...string) string { return filepath.Join(append([]string{dataRoot}, parts...)...) }

// Paths relative to dataRoot
const (
	REACTIONS_JSON               = "reactions.json"
	CATEGORY_COUNTS_RAW_CSV      = "category_counts_raw.csv"
	CATEGORY_COUNTS_COMBINED_CSV = "category_counts_combined.csv"
	SENTIMENT_COUNTS_CSV         = "sentiment_counts.csv"
	ANALYSIS_RAW_JSON            = "analysis_raw.json"
	ANALYSIS_COMBINED_JSON       = "analysis_combined.json"
	ANALYSIS_DUAL_JSON           = "analysis_dual.json"
	// Text sections
	TXT_EXECUTIVE_SUMMARY = "report_sections/01_executive_summary.txt"
	TXT_METHODOLOGY       = "report_sections/02_dataset_and_methodology.txt"
	TXT_REASONS_FOR       = "report_sections/03_reasons_for.txt"
	TXT_REASONS_AGAINST   = "report_sections/04_reasons_against.txt"
	TXT_SUGGESTIONS       = "report_sections/05_suggestions.txt"
	TXT_CONCLUSIONS       = "report_sections/07_conclusions_and_policy_implications.txt"
	LAST_UPDATE_TXT       = "report_sections/last_update.txt" // MOVED here
)

// --- Minimal local model mirrors (unchanged)
type SuggestionCount struct {
	Text  string `json:"text"`
	Count int    `json:"count"`
}
type CategoryCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}
type DailyPoint struct {
	Date  string `json:"date"`
	Count int    `json:"count"`
}
type AggCategory struct {
	Tag, Description string
	Count            int
	Examples         []string
}
type DualAny map[string]any

var dateLayouts = []string{
	time.RFC3339,                    // 2006-01-02T15:04:05Z07:00
	"2006-01-02T15:04:05.000Z07:00", // RFC3339 with milliseconds
	"2006-01-02",                    // 2025-10-02
	"2006/01/02", "2006/1/2",        // 2025/10/2
	"02-01-2006", "2-1-2006", // 02-10-2025
	"02/01/2006", "2/1/2006", // 02/10/2025
	"02 Jan 2006", // 02 Oct 2025
	"2006-01-02 15:04", "02-01-2006 15:04",
}

// Dutch month names
var dutchMonths = map[string]time.Month{
	"januari":   time.January,
	"februari":  time.February,
	"maart":     time.March,
	"april":     time.April,
	"mei":       time.May,
	"juni":      time.June,
	"juli":      time.July,
	"augustus":  time.August,
	"september": time.September,
	"oktober":   time.October,
	"november":  time.November,
	"december":  time.December,
}

// e.g. "02 oktober 2025 (19:43)" or "2 oktober 2025" (no time)
var reDutch = regexp.MustCompile(`^\s*(\d{1,2})\s+([A-Za-z]+)\s+(\d{4})(?:\s*\((\d{1,2}):(\d{2})\))?\s*$`)

func parseDutchDate(s string) (time.Time, bool) {
	m := reDutch.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return time.Time{}, false
	}
	day, _ := strconv.Atoi(m[1])
	monthWord := strings.ToLower(m[2])
	year, _ := strconv.Atoi(m[3])
	hh, mm := 0, 0
	if m[4] != "" && m[5] != "" {
		hh, _ = strconv.Atoi(m[4])
		mm, _ = strconv.Atoi(m[5])
	}
	mon, ok := dutchMonths[monthWord]
	if !ok {
		return time.Time{}, false
	}
	// Use local time (Europe/Amsterdam usually), but time.Local is fine here.
	return time.Date(year, mon, day, hh, mm, 0, 0, time.Local), true
}

func parseDateFlexible(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	// Try built-ins first
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	// Try Dutch format
	if t, ok := parseDutchDate(s); ok {
		return t, true
	}
	return time.Time{}, false
}

func mustReadJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func loadReactions(path string) ([]Reaction, error) {
	var rs []Reaction
	if err := mustReadJSONFile(path, &rs); err != nil {
		return nil, err
	}
	return rs, nil
}

func loadAggregate(path string) (Aggregate, error) {
	var a Aggregate
	if err := mustReadJSONFile(path, &a); err != nil {
		return Aggregate{}, err
	}
	return a, nil
}

func loadDual(path string) (DualAny, error) {
	var d DualAny
	if err := mustReadJSONFile(path, &d); err != nil {
		return nil, err
	}
	return d, nil
}

func loadCategoriesCSV(path string) ([]CategoryCount, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	var out []CategoryCount
	for i, row := range rows {
		if i == 0 {
			continue
		}
		if len(row) < 2 {
			continue
		}
		tag := strings.TrimSpace(row[0])
		val, _ := strconv.Atoi(strings.TrimSpace(row[1]))
		out = append(out, CategoryCount{Tag: tag, Count: val})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out, nil
}

func loadSentimentCSV(path string) (Sentiment, error) {
	f, err := os.Open(path)
	if err != nil {
		return Sentiment{}, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	rows, err := r.ReadAll()
	if err != nil {
		return Sentiment{}, err
	}

	var s Sentiment
	for i, row := range rows {
		if i == 0 {
			continue
		}
		if len(row) < 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(row[0]))
		val, _ := strconv.Atoi(strings.TrimSpace(row[1]))
		switch key {
		case "favor", "for", "pro":
			s.Favor += val
		case "oppose", "against", "contra":
			s.Oppose += val
		case "mixed":
			s.Mixed += val
		case "neutral":
			s.Neutral += val
		}
	}
	return s, nil
}

func loadTextOrEmpty(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		log.Printf("warning: cannot read %s: %v", path, err)
		return ""
	}

	text := string(b)
	lines := strings.Split(strings.TrimSpace(text), "\n")

	if len(lines) == 1 {
		return lines[0]
	}
	var sb strings.Builder
	sb.WriteString("<ul>\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		line = strings.TrimLeft(line, "-•* ")
		if line != "" {
			sb.WriteString(fmt.Sprintf("  <li>%s</li>\n", line))
		}
	}
	sb.WriteString("</ul>")
	return sb.String()
}

func topN[T any](in []T, n int) []T {
	if n <= 0 || len(in) <= n {
		return in
	}
	return in[:n]
}

func countSuggestions(sugs []string) []SuggestionCount {
	freq := map[string]int{}
	order := []string{}
	for _, s := range sugs {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if _, ok := freq[k]; !ok {
			order = append(order, k)
		}
		freq[k]++
	}
	out := make([]SuggestionCount, 0, len(freq))
	for _, k := range order {
		out = append(out, SuggestionCount{Text: k, Count: freq[k]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}

// (date parsing helpers left unchanged from your file)

func makeDaily(rs []Reaction) []DailyPoint {
	counts := map[string]int{}
	for _, r := range rs {
		if t, ok := parseDateFlexible(r.Date); ok {
			key := t.Format("2006-01-02")
			counts[key]++
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]DailyPoint, 0, len(keys))
	for _, k := range keys {
		out = append(out, DailyPoint{Date: k, Count: counts[k]})
	}
	return out
}

type SummaryPayload struct {
	TotalReactions       int                 `json:"total_reactions"`
	Daily                []DailyPoint        `json:"daily"`
	Sentiment            Sentiment           `json:"sentiment"`
	CategoriesRaw        []CategoryCount     `json:"categories_raw"`
	CategoriesCombined   []CategoryCount     `json:"categories_combined"`
	TopCategories        []CategoryCount     `json:"top_categories"`
	TopSuggestions       []SuggestionCount   `json:"top_suggestions"`
	Evidence             map[string][]string `json:"evidence"`
	CategoryDescriptions map[string]string   `json:"category_descriptions"`
	Dual                 map[string]any      `json:"dual,omitempty"`
	TxtExecutiveSummary  string              `json:"txt_executive_summary"`
	TxtMethodology       string              `json:"txt_methodology"`
	TxtReasonsFor        string              `json:"txt_reasons_for"`
	TxtReasonsAgainst    string              `json:"txt_reasons_against"`
	TxtSuggestions       string              `json:"txt_suggestions"`
	TxtConclusions       string              `json:"txt_conclusions"`
	LastUpdated          string              `json:"last_updated"`
}

func buildSummary() SummaryPayload {
	var reacs []Reaction
	if rs, e := loadReactions(p(REACTIONS_JSON)); e == nil {
		reacs = rs
	} else {
		log.Printf("warning: load reactions: %v", e)
	}

	var sent Sentiment
	if s, e := loadSentimentCSV(p(SENTIMENT_COUNTS_CSV)); e == nil {
		sent = s
	} else {
		log.Printf("warning: load sentiment: %v", e)
	}

	var catsRaw, catsComb []CategoryCount
	if c, e := loadCategoriesCSV(p(CATEGORY_COUNTS_RAW_CSV)); e == nil {
		catsRaw = c
	} else {
		log.Printf("warning: load raw categories: %v", e)
	}
	if c, e := loadCategoriesCSV(p(CATEGORY_COUNTS_COMBINED_CSV)); e == nil {
		catsComb = c
	} else {
		log.Printf("warning: load combined categories: %v", e)
	}

	var aggCombined, aggRaw Aggregate
	if a, e := loadAggregate(p(ANALYSIS_COMBINED_JSON)); e == nil {
		aggCombined = a
	} else {
		log.Printf("warning: load analysis_combined: %v", e)
	}
	if a, e := loadAggregate(p(ANALYSIS_RAW_JSON)); e == nil {
		aggRaw = a
	} else {
		log.Printf("warning: load analysis_raw: %v", e)
	}

	var dual map[string]any
	if d, e := loadDual(p(ANALYSIS_DUAL_JSON)); e == nil {
		dual = d
	} else {
		log.Printf("info: analysis_dual.json not loaded: %v", e)
	}

	ev := map[string][]string{}
	desc := map[string]string{}
	src := aggCombined
	if len(src.Categories) == 0 {
		src = aggRaw
	}
	for tag, c := range src.Categories {
		if len(c.Examples) > 0 {
			ev[tag] = topN(c.Examples, 5)
		}
		if c.Description != "" {
			desc[tag] = c.Description
		}
	}

	var topSugs []SuggestionCount
	if len(aggCombined.Suggestions) > 0 {
		topSugs = countSuggestions(aggCombined.Suggestions)
	} else if len(aggRaw.Suggestions) > 0 {
		topSugs = countSuggestions(aggRaw.Suggestions)
	}

	total := len(reacs)
	if total == 0 && aggCombined.TotalComments > 0 {
		total = aggCombined.TotalComments
	} else if total == 0 && aggRaw.TotalComments > 0 {
		total = aggRaw.TotalComments
	}

	txtExec := loadTextOrEmpty(p(TXT_EXECUTIVE_SUMMARY))
	txtMethod := loadTextOrEmpty(p(TXT_METHODOLOGY))
	txtFor := loadTextOrEmpty(p(TXT_REASONS_FOR))
	txtAgainst := loadTextOrEmpty(p(TXT_REASONS_AGAINST))
	txtSugs := loadTextOrEmpty(p(TXT_SUGGESTIONS))
	txtConcl := loadTextOrEmpty(p(TXT_CONCLUSIONS))

	lastUpdated := ""
	if b, e := os.ReadFile(p(LAST_UPDATE_TXT)); e == nil {
		lastUpdated = strings.TrimSpace(string(b))
	} else {
		log.Printf("info: last update not found: %v", e)
	}

	return SummaryPayload{
		TotalReactions:     total,
		Daily:              makeDaily(reacs),
		Sentiment:          sent,
		CategoriesRaw:      catsRaw,
		CategoriesCombined: catsComb,
		TopCategories: topN(func() []CategoryCount {
			if len(catsComb) > 0 {
				return catsComb
			}
			return catsRaw
		}(), 10),
		TopSuggestions:       topSugs,
		Evidence:             ev,
		CategoryDescriptions: desc,
		Dual:                 dual,
		TxtExecutiveSummary:  txtExec,
		TxtMethodology:       txtMethod,
		TxtReasonsFor:        txtFor,
		TxtReasonsAgainst:    txtAgainst,
		TxtSuggestions:       txtSugs,
		TxtConclusions:       txtConcl,
		LastUpdated:          lastUpdated,
	}
}

func handleIndex(w http.ResponseWriter, r *http.Request) {
	t := template.Must(template.New("index").Parse(indexHTML))
	data := struct{ Title string }{
		Title: "Blijf5 — Public Reactions to the Naturalisation Draft (5→10 years)",
	}
	if err := t.Execute(w, data); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
}

func handleSummary(w http.ResponseWriter, r *http.Request) {
	p := buildSummary()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p)
}

func runServer() error {
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ContinueOnError)

	http.HandleFunc("/", handleIndex)
	http.HandleFunc("/data/summary.json", handleSummary)
	http.HandleFunc("/data/comments", handleCommentsAPI)

	log.Printf("Serving %s (data root: %s)", LISTEN_ADDR, dataRoot)
	return http.ListenAndServe(LISTEN_ADDR, nil)
}

// =============================
// Comments API (search + pagination + parsing inner JSON)
// =============================

// Reflection helpers to flexibly read fields from Reaction
func getStringFieldByName(v reflect.Value, names ...string) (string, bool) {
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return "", false
	}
	for _, n := range names {
		f := v.FieldByName(n)
		if f.IsValid() && f.Kind() == reflect.String {
			return f.String(), true
		}
	}
	return "", false
}

func getReactionText(r Reaction) string {
	v := reflect.ValueOf(r)
	if s, ok := getStringFieldByName(v, "Text", "Comment", "Content", "Body"); ok {
		return s
	}
	// Fallback: entire struct
	b, _ := json.Marshal(r)
	return string(b)
}

func getReactionSentiment(r Reaction) string {
	v := reflect.ValueOf(r)
	if s, ok := getStringFieldByName(v, "Sentiment", "Label", "Polarity"); ok {
		return s
	}
	return ""
}

// Embedded JSON shape inside Reaction.Text
type innerComment struct {
	Title    string `json:"title"`
	Author   string `json:"author"`
	Place    string `json:"place"`
	Date     string `json:"date"`
	URL      string `json:"url"`
	FullText string `json:"full_text"`
}

func toISO8601(s string) string {
	if t, ok := parseDateFlexible(s); ok {
		return t.Format(time.RFC3339)
	}
	return ""
}

func previewText(s string, max int) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\t", " ")
	s = regexp.MustCompile(`\s+`).ReplaceAllString(s, " ")
	if len([]rune(s)) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

type CommentItem struct {
	Index     int    `json:"index"`
	ISODate   string `json:"iso_date"`
	Date      string `json:"date"`
	Author    string `json:"author,omitempty"`
	Title     string `json:"title,omitempty"`
	URL       string `json:"url,omitempty"`
	Preview   string `json:"preview,omitempty"`
	FullText  string `json:"full_text,omitempty"`
	Sentiment string `json:"sentiment,omitempty"`
	Place     string `json:"place,omitempty"`
}

type CommentPage struct {
	Page      int           `json:"page"`
	PageSize  int           `json:"page_size"`
	Total     int           `json:"total"`
	TotalPage int           `json:"total_pages"`
	Items     []CommentItem `json:"items"`
	Query     string        `json:"query,omitempty"`
}

func handleCommentsAPI(w http.ResponseWriter, r *http.Request) {
	rs, err := loadReactions(p(REACTIONS_JSON))
	if err != nil {
		http.Error(w, fmt.Sprintf("load reactions: %v", err), http.StatusInternalServerError)
		return
	}

	// Parse query params
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	pageStr := r.URL.Query().Get("page")
	sizeStr := r.URL.Query().Get("page_size")

	page := 1
	if v, err := strconv.Atoi(pageStr); err == nil && v > 0 {
		page = v
	}
	pageSize := 10
	if v, err := strconv.Atoi(sizeStr); err == nil && v > 0 {
		pageSize = v
	}
	if pageSize > 500 {
		pageSize = 500
	}

	lq := strings.ToLower(q)
	var filtered []CommentItem

	for i, rct := range rs {
		rawText := getReactionText(rct)
		author := ""
		title := ""
		urlStr := ""
		full := ""
		place := ""

		// Parse inner JSON if present
		var inner innerComment
		if err := json.Unmarshal([]byte(rawText), &inner); err == nil && (inner.Author != "" || inner.FullText != "") {
			author = strings.TrimSpace(inner.Author)
			title = strings.TrimSpace(inner.Title)
			urlStr = strings.TrimSpace(inner.URL)
			full = strings.TrimSpace(inner.FullText)
			place = strings.TrimSpace(inner.Place)
		} else {
			full = strings.TrimSpace(rawText)
		}

		// Pick date -> ISO
		iso := ""
		if rct.Date != "" {
			iso = toISO8601(rct.Date)
		}
		if iso == "" && inner.Date != "" {
			iso = toISO8601(inner.Date)
		}

		// Search across author/title/full
		if q != "" {
			in := strings.ToLower(author + " " + title + " " + full)
			if !strings.Contains(in, lq) {
				continue
			}
		}

		item := CommentItem{
			Index:     i,
			ISODate:   iso,
			Date:      rct.Date,
			Author:    author,
			Title:     title,
			URL:       urlStr,
			Preview:   previewText(full, 220),
			FullText:  full,
			Sentiment: getReactionSentiment(rct),
			Place:     place,
		}
		filtered = append(filtered, item)
	}

	total := len(filtered)
	totalPages := (total + pageSize - 1) / pageSize
	if totalPages == 0 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
	}

	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	items := filtered[start:end]

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(CommentPage{
		Page:      page,
		PageSize:  pageSize,
		Total:     total,
		TotalPage: totalPages,
		Items:     items,
		Query:     q,
	})
}

// (the long HTML string and comments API remain as in your file)

// =============================
// HTML (Chart.js) + Comments tab
const indexHTML = `
<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8"/>
<meta name="viewport" content="width=device-width,initial-scale=1"/>
<title>{{.Title}}</title>
<meta name="description" content="Live dashboard of public reactions to the Dutch draft bill proposing to extend the naturalisation period from 5 to 10 years. Includes charts, categories, sentiment, and a searchable comments view.">
<link rel="preconnect" href="https://cdn.jsdelivr.net"/>
<script src="https://cdn.jsdelivr.net/npm/chart.js@4.4.1/dist/chart.umd.min.js"></script>
<style>
  :root { --fg:#0f172a; --muted:#64748b; --bg:#f8fafc; --card:#fff; }
  * { box-sizing: border-box; }
  body { margin:0; background:var(--bg); color:var(--fg); font: 15px/1.45 system-ui, -apple-system, Segoe UI, Roboto, Arial; }
  header { background:var(--card); padding:18px 22px; box-shadow:0 1px 0 rgba(0,0,0,.06); position:sticky; top:0; z-index:9; }
  header nav a { text-decoration:none; color:inherit; }
  main { max-width:1200px; margin:22px auto; padding: 0 16px; }
  .grid { display:grid; grid-template-columns: repeat(12, 1fr); gap:18px; }
  .card { background:var(--card); border-radius:12px; padding:14px; box-shadow:0 1px 2px rgba(0,0,0,.05); }
  .col-12 { grid-column: span 12; }
  .col-8 { grid-column: span 8; }
  .col-6 { grid-column: span 6; }
  .col-4 { grid-column: span 4; }
  h1 { margin:0; font-size:22px; }
  h2 { margin:0 0 10px; font-size:17px; }
  h3 { margin:8px 0; font-size:15px; }
  .muted { color:var(--muted); }
  .stat { font-size:34px; font-weight:700; }
  table { width:100%; border-collapse:collapse; }
  th, td { padding:8px 10px; border-bottom:1px solid #e2e8f0; text-align:left; }
  .seg { display:flex; align-items:center; gap:10px; }
  .chips { display:flex; gap:6px; }
  .chip { padding:6px 9px; background:#eef2ff; border-radius:999px; cursor:pointer; user-select:none; display:inline-block; }
  .chip.active { background:#dbeafe; }
  .rich ul { margin: 6px 0 0 18px; }
  .rich li { margin: 2px 0; }
  .rich p { margin: 6px 0; }
  .note { color: var(--muted); font-style: italic; }

  /* Promo/description banner */
  .banner { 
	  background: #f0f7ff; /* light blue tint */
	  border-radius: 12px; 
	  padding: 18px; 
	  box-shadow: 0 2px 4px rgba(0,0,0,.08); 
	  border-left: 5px solid #2563eb; /* deeper blue for emphasis */
	  margin-bottom: 22px;
	}
	
	.banner p { 
	  margin: 6px 0; 
	  font-size: 15px; 
	  line-height: 1.5; 
	}
	
	.banner strong { 
	  color: #1e40af; /* emphasize important bits */
	}
  .scrollbox { max-height: 320px; overflow: auto; border: 1px solid #e2e8f0; border-radius: 8px; padding: 8px; background: #fff; }

  /* Modal */
  #cModal { display:none; position:fixed; inset:0; background:rgba(0,0,0,.45); z-index:9999; align-items:center; justify-content:center; }
  #cModal .panel { background:#fff; max-width:900px; width:92%; max-height:80vh; overflow:auto; border-radius:12px; box-shadow:0 10px 30px rgba(0,0,0,.2); padding:16px; }
</style>
</head>
<body>
<header>
  <h1>Blijf5 — Reactions to the Naturalisation Draft (5→10 years)</h1>
  <nav style="margin-top:8px; display:flex; gap:8px;">
    <a href="#" id="tabLinkDashboard" class="chip active">Dashboard</a>
    <a href="#" id="tabLinkComments" class="chip">Comments</a>
  </nav>
</header>
<main>
  <!-- Dashboard Description Banner -->
  <section class="banner" id="about">
    <p>
      This site summarizes public reactions to the Dutch draft bill to increase the naturalisation period from <strong>5 years to 10 years</strong>.
      Data is sourced from the <a href="https://www.internetconsultatie.nl/naturalisatietermijn/b1/" target="_blank" rel="noopener">official consultation reactions</a> page. 
      Use the <strong>Comments</strong> tab above to search and read the full comments.
      Latest update: <strong><span id="lastUpdated">—</span></strong>.
    </p>
    <p class="muted">
      Learn more at <a href="https://blijf5.nl/" target="_blank" rel="noopener">blijf5.nl</a>.
    </p>	
  </section>

  <!-- DASHBOARD TAB -->
  <div id="tab-dashboard">
    <div class="grid">
      <!-- Executive Summary -->
      <section class="card col-12">
        <h2>Executive Summary</h2>
        <div id="txt-exec" class="rich">Loading…</div>
      </section>

      <section class="card col-4">
        <h2>Total Reactions</h2>
        <div id="total" class="stat">—</div>
        <div class="muted">Total records</div>
      </section>

      <section class="card col-8">
        <h2>Daily Reactions</h2>
        <canvas id="dailyChart" height="110"></canvas>
        <div id="dailyNote" class="note" style="display:none"></div>
      </section>

      <section class="card col-6">
        <div class="seg">
          <h2 style="flex:1">Category Distribution</h2>
          <div class="chips">
            <span class="chip active" data-mode="combined">Combined</span>
            <span class="chip" data-mode="raw">Raw</span>
          </div>
        </div>
        <canvas id="catPie" height="170"></canvas> 
      </section>

      <section class="card col-6">
        <h2>Total Mood Check</h2>
        <canvas id="sentChart" height="170"></canvas>
      </section>

      <section class="card col-12">
        <h2>Dataset & Methodology</h2>
        <div id="txt-method" class="rich">Loading…</div>
      </section>

      <section class="card col-6">
        <h2>Top 10 Categories</h2>
        <table id="topCats"></table>
      </section>

      <section class="card col-6">
		<h2>Suggestions</h2>
		<div id="sugBox" class="scrollbox">
			<ul id="sugList" style="margin:0; padding-left:18px;"></ul>
		</div>
	  </section>

      <section class="card col-6">
        <h2>Reasons — For</h2>
        <div id="txt-for" class="rich"></div>
      </section>
      <section class="card col-6">
        <h2>Reasons — Against</h2>
        <div id="txt-against" class="rich"></div>
      </section>

      <section class="card col-12">
        <h2>Suggestions</h2>
        <div id="txt-suggestions" class="rich"></div>
      </section>

      <section class="card col-12">
        <h2>Conclusion & Policy Implications</h2>
        <div id="txt-conclusions" class="rich"></div>
      </section>

      <section class="card col-12">
        <h2>Evidence Appendix (Structured)</h2>
        <div id="evidence" class="grid" style="grid-template-columns:repeat(3,1fr); gap:12px;"></div>
        <div class="muted">Up to 5 examples per category (if present in analysis JSON)</div>
      </section>
    </div>
  </div>

  <!-- COMMENTS TAB -->
  <div id="tab-comments" style="display:none;">
    <section class="card col-12" style="margin-top:18px;">
      <h2>All Comments</h2>
      <div style="display:flex; gap:8px; align-items:center; margin:10px 0;">
        <input id="cSearch" type="search" placeholder="Search text…" style="flex:1; padding:8px; border:1px solid #e2e8f0; border-radius:8px;">
        <button id="cSearchBtn" class="chip">Search</button>
        <button id="cClearBtn" class="chip">Clear</button>
      </div>
      <div class="muted" id="cMeta"></div>
      <div style="overflow:auto; max-height:60vh; border:1px solid #e2e8f0; border-radius:8px; margin-top:8px;">
        <table id="cTable" style="width:100%; border-collapse:collapse;">
          <thead>
            <tr>
              <th style="padding:8px 10px; border-bottom:1px solid #e2e8f0;">#</th>
              <th style="padding:8px 10px; border-bottom:1px solid #e2e8f0;">Author</th>
              <th style="padding:8px 10px; border-bottom:1px solid #e2e8f0;">City</th>              
              <th style="padding:8px 10px; border-bottom:1px solid #e2e8f0;">Date (ISO)</th>
              <th style="padding:8px 10px; border-bottom:1px solid #e2e8f0;">Preview</th>
              <th style="padding:8px 10px; border-bottom:1px solid #e2e8f0;">Link</th>
            </tr>
          </thead>
          <tbody id="cBody"></tbody>
        </table>
      </div>
      <div style="display:flex; gap:8px; justify-content:flex-end; align-items:center; margin-top:10px;">
        <button id="cPrev" class="chip">Prev</button>
        <span id="cPageInfo" class="muted"></span>
        <button id="cNext" class="chip">Next</button>
        <label class="muted" style="margin-left:12px;">Page size
          <select id="cPageSize" style="margin-left:6px; padding:4px; border:1px solid #e2e8f0; border-radius:6px;">
            <option selected>10</option>
            <option>25</option>
            <option>50</option>
            <option>100</option>
            <option>200</option>
          </select>
        </label>
      </div>
    </section>
  </div>

  <!-- Modal for full text -->
  <div id="cModal">
    <div class="panel">
      <div style="display:flex; justify-content:space-between; align-items:center; gap:12px;">
        <h3 id="cModalTitle" style="margin:0; font-size:16px;">Comment</h3>
        <button id="cModalClose" class="chip">Close</button>
      </div>
      <div class="muted" id="cModalMeta" style="margin:6px 0 12px;"></div>
      <pre id="cModalBody" style="white-space:pre-wrap; font: 14px/1.5 ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, 'Liberation Mono', 'Courier New', monospace;"></pre>
    </div>
  </div>
</main>

<script>
// Render text: if any line starts with '-', '•', or '*', treat as bullets; else paragraphs.
function renderSmart(text) {
  var lines = (text || "").split(/\r?\n/).map(function(l){ return l.trim(); });
  var nonEmpty = lines.filter(function(x){ return !!x; });
  if (!nonEmpty.length) return "<div class='muted'>No content</div>";
  var bulletLines = nonEmpty.filter(function(l){ return /^[-•*]\s+/.test(l); });
  if (bulletLines.length > 0) {
    var items = nonEmpty.filter(function(l){ return /^[-•*]\s+/.test(l); })
      .map(function(l){ return "<li>" + l.replace(/^[-•*]\s*/, "") + "</li>"; });
    return "<ul>" + items.join("") + "</ul>";
  }
  return nonEmpty.map(function(p){ return "<p>" + p + "</p>"; }).join("");
}

async function fetchSummary(){
  var r = await fetch('/data/summary.json');
  if(!r.ok){ throw new Error(await r.text()); }
  return await r.json();
}

function table(el, rows, headers){
  el.innerHTML = '';
  var thead = document.createElement('thead');
  thead.innerHTML = '<tr>' + headers.map(function(h){return '<th>'+h+'</th>';}).join('') + '</tr>';
  var tbody = document.createElement('tbody');
  rows.forEach(function(r){
    var tr = document.createElement('tr');
    r.forEach(function(c){
      var td = document.createElement('td');
      td.textContent = c;
      tr.appendChild(td);
    });
    tbody.appendChild(tr);
  });
  el.appendChild(thead); el.appendChild(tbody);
}

function rgba(i, a){ var base=[
  [54,162,235],[255,99,132],[255,205,86],[75,192,192],[153,102,255],[255,159,64],
  [201,203,207],[99,255,132],[86,75,192],[192,75,75],[64,159,255],[132,99,255]
]; var c=base[i%base.length]; return 'rgba('+c[0]+','+c[1]+','+c[2]+','+a+')'; }

(async function(){
  var data = await fetchSummary();

  // Set last update in banner
  document.getElementById('lastUpdated').textContent = data.last_updated || '—';

  // TEXT blocks with bullet detection
  var setSmart = function(id, txt){ document.getElementById(id).innerHTML = renderSmart(txt||""); };
  setSmart('txt-exec', data.txt_executive_summary);
  setSmart('txt-method', data.txt_methodology);
  setSmart('txt-for', data.txt_reasons_for);
  setSmart('txt-against', data.txt_reasons_against);
  setSmart('txt-suggestions', data.txt_suggestions);
  setSmart('txt-conclusions', data.txt_conclusions);

  // Total
  document.getElementById('total').textContent = data.total_reactions || 0;

  // Daily line
  var dailyEl = document.getElementById('dailyChart');
  var dailyNote = document.getElementById('dailyNote');
  var dLabels = (data.daily||[]).map(function(d){return d.date;});
  var dValues = (data.daily||[]).map(function(d){return d.count;});
  var labels = dLabels.length ? dLabels : ["—"];
  var values = dValues.length ? dValues : [0];
  if (!dLabels.length) {
    dailyNote.style.display = "block";
    dailyNote.textContent = "No parseable dates found in reactions; showing placeholder.";
  }
  new Chart(dailyEl, {
    type:'line',
    data:{ labels:labels, datasets:[{ label:'Reactions', data:values, borderColor:rgba(0,1), backgroundColor:rgba(0,.15), fill:true, tension:.25 }]},
    options:{ responsive:true, plugins:{ legend:{display:false}}, scales:{ x:{ grid:{display:false}}}}
  });

  // Sentiment bar
  var s = data.sentiment||{};
  var sentLabels = ['Favor','Oppose','Mixed','Neutral'];
  var sentValues = [s.favor||0, s.oppose||0, s.mixed||0, s.neutral||0];
  new Chart(document.getElementById('sentChart'), {
    type:'bar',
    data:{ labels:sentLabels, datasets:[{ label:'Count', data:sentValues, backgroundColor:[rgba(3,.7),rgba(1,.7),rgba(2,.7),rgba(0,.7)] }]},
    options:{ responsive:true, plugins:{ legend:{display:false}}}
  });

  // Category pie (toggle)
  var toPairs = function(arr){ return (arr||[]).map(function(c){ return [ (c.tag||'').replaceAll('_',' '), c.count||0 ]; }); };
  var catMode = 'combined';
  var catData = { combined: toPairs(data.categories_combined), raw: toPairs(data.categories_raw) };
  var pieCtx = document.getElementById('catPie');
  var catChart = new Chart(pieCtx, {
    type:'pie',
    data:{ labels: catData[catMode].map(function(r){return r[0];}), datasets:[{ data: catData[catMode].map(function(r){return r[1];}), backgroundColor: catData[catMode].map(function(_,i){return rgba(i,.85);}) }]},
    options:{ responsive:true }
  });
  document.querySelectorAll('.chip').forEach(function(ch){
    ch.addEventListener('click', function(){
      if (!ch.dataset.mode) return;
      document.querySelectorAll('.chip').forEach(function(x){ if (x.dataset.mode) x.classList.remove('active'); });
      ch.classList.add('active');
      catMode = ch.dataset.mode;
      var pairs = catData[catMode] || [];
      catChart.data.labels = pairs.map(function(r){return r[0];});
      catChart.data.datasets[0].data = pairs.map(function(r){return r[1];});
      catChart.data.datasets[0].backgroundColor = pairs.map(function(_,i){return rgba(i,.85);});
      catChart.update();
    });
  });

  // Top 10 categories
  var topRows = (data.top_categories||[]).map(function(c){return [(c.tag||'').replaceAll('_',' '), c.count||0];});
  table(document.getElementById('topCats'), topRows, ['Category','Count']);

  // Top suggestions
  var sugList = document.getElementById('sugList');
	sugList.innerHTML = '';
	(data.top_suggestions || []).forEach(function(s) {
	  var text = (s && typeof s === 'object') ? (s.text || '') : (s || '');
	  if (!text) return;
	  var li = document.createElement('li');
	  li.textContent = text;
	  sugList.appendChild(li);
	});

  // Evidence (structured)
  var evBox = document.getElementById('evidence');
  var ev = data.evidence || {};
  var tags = Object.keys(ev).sort();
  tags.forEach(function(tag){
    var card = document.createElement('section');
    card.className = 'card';
    var h = document.createElement('h3'); h.textContent = tag.replaceAll('_',' ');
    var ul = document.createElement('ul');
    (ev[tag]||[]).forEach(function(t){
      var li = document.createElement('li'); li.textContent = t; ul.appendChild(li);
    });
    card.appendChild(h); card.appendChild(ul); evBox.appendChild(card);
  });
})();

// Tabs + Comments client (unchanged except page size default 50)
var tabDash = document.getElementById('tab-dashboard');
var tabComments = document.getElementById('tab-comments');
var linkDash = document.getElementById('tabLinkDashboard');
var linkComments = document.getElementById('tabLinkComments');
function activateTab(which){
  if (which === 'comments'){
    tabDash.style.display = 'none';
    tabComments.style.display = 'block';
    linkDash.classList.remove('active');
    linkComments.classList.add('active');
    if (!activateTab._commentsLoaded){ loadComments(); activateTab._commentsLoaded = true; }
  } else {
    tabDash.style.display = 'block';
    tabComments.style.display = 'none';
    linkComments.classList.remove('active');
    linkDash.classList.add('active');
  }
}
linkDash.addEventListener('click', function(e){ e.preventDefault(); activateTab('dashboard'); });
linkComments.addEventListener('click', function(e){ e.preventDefault(); activateTab('comments'); });

var cState = { page:1, pageSize:10, q:'' };
function cQS(){ var p = new URLSearchParams(); p.set('page', String(cState.page)); p.set('page_size', String(cState.pageSize)); if (cState.q) p.set('q', cState.q); return p.toString(); }
async function fetchComments(){ var r = await fetch('/data/comments?' + cQS()); if (!r.ok) throw new Error(await r.text()); return await r.json(); }
function renderCommentsPage(p){
  var tbody = document.getElementById('cBody');
  var meta = document.getElementById('cMeta');
  var pageInfo = document.getElementById('cPageInfo');
  tbody.innerHTML = '';
  (p.items||[]).forEach(function(it){
    var tr = document.createElement('tr');
    tr.dataset.index = String(it.index || 0);
    tr.dataset.author = it.author || '';
    tr.dataset.place  = it.place  || '';
    tr.dataset.date = it.iso_date || it.date || '';
    tr.dataset.full = it.full_text || '';
    tr.dataset.title = it.title || '';
    function mkTd(text){ var x=document.createElement('td'); x.style.padding='8px 10px'; x.style.borderBottom='1px solid #e2e8f0'; x.textContent=text; return x; }
    tr.appendChild(mkTd(String(it.index)));
    tr.appendChild(mkTd(it.author || ''));
    tr.appendChild(mkTd(it.place  || ''));
    tr.appendChild(mkTd(it.iso_date || ''));
    var prevTd = document.createElement('td'); prevTd.style.padding='8px 10px'; prevTd.style.borderBottom='1px solid #e2e8f0';
    var cap = it.preview || ''; if (it.title) cap = it.title + ' — ' + cap; prevTd.textContent = cap; tr.appendChild(prevTd);
    var linkTd = document.createElement('td'); linkTd.style.padding='8px 10px'; linkTd.style.borderBottom='1px solid #e2e8f0';
    if (it.url) { var a = document.createElement('a'); a.href = it.url; a.target = '_blank'; a.rel = 'noopener noreferrer'; a.textContent = 'Open'; a.className = 'chip'; linkTd.appendChild(a); }
    tr.appendChild(linkTd);
    tr.addEventListener('click', function(e){
	  if (e.target && e.target.tagName === 'A') return;
	
	  var title = tr.dataset.title || 'Comment';
	  var metaTxt = '';
	
	  if (tr.dataset.author) metaTxt += 'Author: ' + tr.dataset.author;
	  if (tr.dataset.place)  { if (metaTxt) metaTxt += ' · '; metaTxt += 'City: ' + tr.dataset.place; } // NEW
	  if (tr.dataset.date)   { if (metaTxt) metaTxt += ' · '; metaTxt += 'Date: ' + tr.dataset.date; }
	
	  document.getElementById('cModalTitle').textContent = title;
	  document.getElementById('cModalMeta').textContent  = metaTxt;
	  document.getElementById('cModalBody').textContent  = tr.dataset.full || '';
	  document.getElementById('cModal').style.display    = 'flex';
	});
    tbody.appendChild(tr);
  });
  meta.textContent = String(p.total || 0) + ' results' + (p.query ? (' for "' + p.query + '"') : '');
  pageInfo.textContent = "Page " + p.page + " / " + p.total_pages;
  document.getElementById('cPrev').disabled = p.page <= 1;
  document.getElementById('cNext').disabled = p.page >= p.total_pages;
}
async function loadComments(){ renderCommentsPage({items:[], total:0, page:1, total_pages:1}); var data = await fetchComments(); renderCommentsPage(data); }
document.getElementById('cPrev').addEventListener('click', async function(){ if (cState.page > 1){ cState.page--; renderCommentsPage(await fetchComments()); } });
document.getElementById('cNext').addEventListener('click', async function(){ cState.page++; renderCommentsPage(await fetchComments()); });
document.getElementById('cPageSize').addEventListener('change', async function(e){ cState.pageSize = parseInt(e.target.value, 10) || 10; cState.page = 1; renderCommentsPage(await fetchComments()); });
document.getElementById('cSearchBtn').addEventListener('click', async function(){ var v = document.getElementById('cSearch').value.trim(); cState.q = v; cState.page = 1; renderCommentsPage(await fetchComments()); });
document.getElementById('cClearBtn').addEventListener('click', async function(){ document.getElementById('cSearch').value = ''; cState.q = ''; cState.page = 1; renderCommentsPage(await fetchComments()); });
document.getElementById('cModalClose').addEventListener('click', function(){ document.getElementById('cModal').style.display = 'none'; });
document.getElementById('cModal').addEventListener('click', function(e){ if (e.target === document.getElementById('cModal')) { document.getElementById('cModal').style.display = 'none'; } });
</script>
</body>
</html>
`
