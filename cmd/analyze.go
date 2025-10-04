package cmd

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"github.com/spf13/cobra"
)

// Flags
var (
	modelName string
	chunkSize int
	aworkdir  string // NEW
)

func init() {
	analyzeCmd.Flags().StringVar(&modelName, "model", "gpt-4o-mini", "OpenAI model name")
	analyzeCmd.Flags().IntVar(&chunkSize, "chunk", 30, "reactions per request")
	analyzeCmd.Flags().StringVar(&aworkdir, "workdir", "data/releases/local", "directory to read/write analysis files")
	rootCmd.AddCommand(analyzeCmd)
}

var analyzeCmd = &cobra.Command{
	Use:   "analyze",
	Short: "Analyze reactions.json with OpenAI and aggregate results (combined & raw)",
	RunE: func(cmd *cobra.Command, args []string) error {
		inFile := filepath.Join(aworkdir, "reactions.json")
		return runAnalyze(inFile, modelName, chunkSize, aworkdir)
	},
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func writeCategoryCSV(path string, cats map[string]Category) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	type kv struct {
		tag string
		cnt int
	}
	var rows []kv
	for tag, c := range cats {
		rows = append(rows, kv{tag, c.Count})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].cnt > rows[j].cnt })

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()

	if err := w.Write([]string{"category_tag", "count"}); err != nil {
		return err
	}
	for _, r := range rows {
		if err := w.Write([]string{r.tag, fmt.Sprintf("%d", r.cnt)}); err != nil {
			return err
		}
	}
	return nil
}

func writeSentimentCSV(path string, s Sentiment) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()

	if err := w.Write([]string{"sentiment", "count"}); err != nil {
		return err
	}
	rows := [][]string{
		{"favor", fmt.Sprintf("%d", s.Favor)},
		{"oppose", fmt.Sprintf("%d", s.Oppose)},
		{"mixed", fmt.Sprintf("%d", s.Mixed)},
		{"neutral", fmt.Sprintf("%d", s.Neutral)},
	}
	for _, row := range rows {
		if err := w.Write(row); err != nil {
			return err
		}
	}
	return nil
}

func chunk[T any](in []T, n int) [][]T {
	if n <= 0 {
		return [][]T{in}
	}
	var out [][]T
	for i := 0; i < len(in); i += n {
		j := i + n
		if j > len(in) {
			j = len(in)
		}
		out = append(out, in[i:j])
	}
	return out
}

func normTag(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, "/", "_")
	ws := regexp.MustCompile(`\s+`)
	s = ws.ReplaceAllString(s, "_")
	return strings.Trim(s, "_")
}

func uniqAppend(dst []string, items ...string) []string {
	seen := make(map[string]struct{}, len(dst))
	for _, d := range dst {
		seen[d] = struct{}{}
	}
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if _, ok := seen[it]; !ok {
			dst = append(dst, it)
			seen[it] = struct{}{}
		}
	}
	return dst
}

func analyzeChunkWithKnownTags(ctx context.Context, cli *openai.Client, model string, reactions []Reaction, knownTags []string) (ChunkResult, error) {
	type mini struct {
		URL      string `json:"url,omitempty"`
		FullText string `json:"full_text"`
	}
	mins := make([]mini, 0, len(reactions))
	for _, r := range reactions {
		mins = append(mins, mini{URL: r.URL, FullText: r.FullText})
	}
	inputJSON, _ := json.Marshal(mins)

	known := ""
	if len(knownTags) > 0 {
		known = "\n\nKnown category tags from previous batches (prefer these exact names):\n- " +
			strings.Join(knownTags, "\n- ")
	}

	sys := `You are an analyst reviewing public comments on a Dutch law proposal to extend the naturalisation term to 10 years.

Return JSON ONLY that matches this schema (no extra text):

{
  "categories": [
    { "tag": "snake_case_short_label", "description": "1–2 sentences", "count": 0, "examples": ["excerpt1", "excerpt2"] }
  ],
  "sentiment": { "favor": 0, "oppose": 0, "mixed": 0, "neutral": 0 },
  "reasons": { "support": ["..."], "oppose": ["..."] },
  "suggestions": ["..."]
}

- Merge semantically similar categories before outputting JSON.
- Ensure favor+oppose+mixed+neutral == number_of_comments_in_this_batch.`

	user := fmt.Sprintf(`Here is the JSON array of comments (url, full_text):
%s
number_of_comments_in_this_batch: %d%s

Produce the CONSOLIDATED JSON object as specified above. Do not include any prose outside JSON.`,
		string(inputJSON), len(mins), known)

	req := openai.ChatCompletionRequest{
		Model:       model,
		Temperature: 0.2,
		Messages: []openai.ChatCompletionMessage{
			{Role: openai.ChatMessageRoleSystem, Content: sys},
			{Role: openai.ChatMessageRoleUser, Content: user},
		},
		ResponseFormat: &openai.ChatCompletionResponseFormat{
			Type: openai.ChatCompletionResponseFormatTypeJSONObject,
		},
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := cli.CreateChatCompletion(ctx, req)
		if err == nil {
			var out ChunkResult
			raw := strings.TrimSpace(resp.Choices[0].Message.Content)
			if err := json.Unmarshal([]byte(raw), &out); err != nil {
				raw = strings.TrimPrefix(raw, "```json")
				raw = strings.TrimPrefix(raw, "```")
				raw = strings.TrimSuffix(raw, "```")
				if err2 := json.Unmarshal([]byte(strings.TrimSpace(raw)), &out); err2 != nil {
					return ChunkResult{}, fmt.Errorf("json parse failed: %v\npayload: %s", err2, raw)
				}
			}
			return out, nil
		}
		lastErr = err
		time.Sleep(time.Duration(1+attempt) * time.Second)
	}
	return ChunkResult{}, lastErr
}

func analyzeChunkRaw(ctx context.Context, cli *openai.Client, model string, reactions []Reaction) (ChunkResult, error) {
	type mini struct {
		URL      string `json:"url,omitempty"`
		FullText string `json:"full_text"`
	}
	mins := make([]mini, 0, len(reactions))
	for _, r := range reactions {
		mins = append(mins, mini{URL: r.URL, FullText: r.FullText})
	}
	inputJSON, _ := json.Marshal(mins)

	sys := `You are an analyst reviewing public comments on a Dutch law proposal to extend the naturalisation term to 10 years.

Return JSON ONLY that matches this schema (no extra text):
{
  "categories": [
    { "tag": "short_snake_case_label", "description": "1–2 sentences", "count": 0, "examples": ["excerpt1", "excerpt2"] }
  ],
  "sentiment": { "favor": 0, "oppose": 0, "mixed": 0, "neutral": 0 },
  "reasons": { "support": ["..."], "oppose": ["..."] },
  "suggestions": ["..."]
}

- DO NOT MERGE similar tags in this raw pass.
- Assign every comment to exactly one sentiment bucket.`

	user := fmt.Sprintf(`Here is the JSON array of comments (url, full_text):
%s
number_of_comments_in_this_batch: %d

Produce the JSON object as specified above. Do not include any prose outside JSON.`,
		string(inputJSON), len(mins))

	req := openai.ChatCompletionRequest{
		Model:       model,
		Temperature: 0.2,
		Messages: []openai.ChatCompletionMessage{
			{Role: openai.ChatMessageRoleSystem, Content: sys},
			{Role: openai.ChatMessageRoleUser, Content: user},
		},
		ResponseFormat: &openai.ChatCompletionResponseFormat{
			Type: openai.ChatCompletionResponseFormatTypeJSONObject,
		},
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := cli.CreateChatCompletion(ctx, req)
		if err == nil {
			var out ChunkResult
			raw := strings.TrimSpace(resp.Choices[0].Message.Content)
			if err := json.Unmarshal([]byte(raw), &out); err != nil {
				raw = strings.TrimPrefix(raw, "```json")
				raw = strings.TrimPrefix(raw, "```")
				raw = strings.TrimSuffix(raw, "```")
				if err2 := json.Unmarshal([]byte(strings.TrimSpace(raw)), &out); err2 != nil {
					return ChunkResult{}, fmt.Errorf("json parse failed: %v\npayload: %s", err2, raw)
				}
			}
			return out, nil
		}
		lastErr = err
		time.Sleep(time.Duration(1+attempt) * time.Second)
	}
	return ChunkResult{}, lastErr
}

func mergeResults(dst *Aggregate, chunk ChunkResult) {
	for _, c := range chunk.Categories {
		tag := normTag(c.Tag)
		if tag == "" {
			continue
		}
		if existing, ok := dst.Categories[tag]; ok {
			existing.Count += c.Count
			if existing.Description == "" {
				existing.Description = c.Description
			}
			existing.Examples = uniqAppend(existing.Examples, c.Examples...)
			dst.Categories[tag] = existing
		} else {
			c.Tag = tag
			dst.Categories[tag] = c
		}
	}
	dst.Sentiment.Favor += chunk.Sentiment.Favor
	dst.Sentiment.Oppose += chunk.Sentiment.Oppose
	dst.Sentiment.Mixed += chunk.Sentiment.Mixed
	dst.Sentiment.Neutral += chunk.Sentiment.Neutral

	dst.Reasons.Support = uniqAppend(dst.Reasons.Support, chunk.Reasons.Support...)
	dst.Reasons.Oppose = uniqAppend(dst.Reasons.Oppose, chunk.Reasons.Oppose...)
	dst.Suggestions = uniqAppend(dst.Suggestions, chunk.Suggestions...)
}

func recomputePercentages(s *Sentiment) {
	total := s.Favor + s.Oppose + s.Mixed + s.Neutral
	if total == 0 {
		return
	}
	s.Percentages = map[string]float64{
		"favor":   (float64(s.Favor) / float64(total)) * 100.0,
		"oppose":  (float64(s.Oppose) / float64(total)) * 100.0,
		"mixed":   (float64(s.Mixed) / float64(total)) * 100.0,
		"neutral": (float64(s.Neutral) / float64(total)) * 100.0,
	}
}

func runAnalyze(file string, model string, chunkSize int, outdir string) error {
	apiKey := os.Getenv("OPENAI_API_KEY")
	if apiKey == "" {
		return fmt.Errorf("please set OPENAI_API_KEY")
	}
	cli := openai.NewClient(apiKey)

	var reactions []Reaction
	if err := readJSON(file, &reactions); err != nil {
		return err
	}
	if len(reactions) == 0 {
		return fmt.Errorf("no reactions found in %s", file)
	}
	log.Printf("Loaded %d reactions from %s", len(reactions), file)

	parts := chunk(reactions, chunkSize)

	combinedAgg := Aggregate{
		Categories:    map[string]Category{},
		Sentiment:     Sentiment{},
		Reasons:       Reasons{},
		Suggestions:   []string{},
		TotalComments: len(reactions),
	}
	ctx := context.Background()
	seen := make([]string, 0, 64)

	for i, p := range parts {
		log.Printf("[COMBINED] Analyzing chunk %d/%d (%d comments)...", i+1, len(parts), len(p))
		res, err := analyzeChunkWithKnownTags(ctx, cli, model, p, seen)
		if err != nil {
			return fmt.Errorf("combined chunk %d failed: %w", i+1, err)
		}
		for _, c := range res.Categories {
			seen = append(seen, normTag(c.Tag))
		}
		mergeResults(&combinedAgg, res)
	}
	recomputePercentages(&combinedAgg.Sentiment)

	if err := writeJSON(filepath.Join(outdir, "analysis_combined.json"), combinedAgg); err != nil {
		return err
	}
	if err := writeCategoryCSV(filepath.Join(outdir, "category_counts_combined.csv"), combinedAgg.Categories); err != nil {
		return err
	}

	rawAgg := Aggregate{
		Categories:    map[string]Category{},
		Sentiment:     Sentiment{},
		Reasons:       Reasons{},
		Suggestions:   []string{},
		TotalComments: len(reactions),
	}
	for i, p := range parts {
		log.Printf("[RAW] Analyzing chunk %d/%d (%d comments)...", i+1, len(parts), len(p))
		res, err := analyzeChunkRaw(ctx, cli, model, p)
		if err != nil {
			return fmt.Errorf("raw chunk %d failed: %w", i+1, err)
		}
		mergeResults(&rawAgg, res)
	}
	recomputePercentages(&rawAgg.Sentiment)

	if err := writeJSON(filepath.Join(outdir, "analysis_raw.json"), rawAgg); err != nil {
		return err
	}
	if err := writeCategoryCSV(filepath.Join(outdir, "category_counts_raw.csv"), rawAgg.Categories); err != nil {
		return err
	}
	if err := writeSentimentCSV(filepath.Join(outdir, "sentiment_counts.csv"), combinedAgg.Sentiment); err != nil {
		return err
	}

	type dualOut struct {
		Categories         map[string]Category `json:"categories"`          // RAW
		CombinedCategories map[string]Category `json:"combined_categories"` // COMBINED
		Sentiment          Sentiment           `json:"sentiment"`
		Reasons            Reasons             `json:"reasons"`
		Suggestions        []string            `json:"suggestions"`
		TotalComments      int                 `json:"total_comments"`
	}
	dual := dualOut{
		Categories:         rawAgg.Categories,
		CombinedCategories: combinedAgg.Categories,
		Sentiment:          combinedAgg.Sentiment,
		Reasons:            combinedAgg.Reasons,
		Suggestions:        combinedAgg.Suggestions,
		TotalComments:      len(reactions),
	}
	if err := writeJSON(filepath.Join(outdir, "analysis_dual.json"), dual); err != nil {
		return err
	}

	log.Printf("Done.\n- %s\n- %s\n- %s\n- %s\n- %s\n- %s",
		filepath.Join(outdir, "analysis_combined.json"),
		filepath.Join(outdir, "analysis_raw.json"),
		filepath.Join(outdir, "analysis_dual.json"),
		filepath.Join(outdir, "category_counts_combined.csv"),
		filepath.Join(outdir, "category_counts_raw.csv"),
		filepath.Join(outdir, "sentiment_counts.csv"))
	return nil
}
