package cmd

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"github.com/spf13/cobra"
)

var (
	inFile    string
	modelName string
	chunkSize int
)

func init() {
	analyzeCmd.Flags().StringVar(&inFile, "file", "reactions.json", "path to reactions.json")
	analyzeCmd.Flags().StringVar(&modelName, "model", "gpt-4o-mini", "OpenAI model name")
	analyzeCmd.Flags().IntVar(&chunkSize, "chunk", 30, "reactions per request")
	rootCmd.AddCommand(analyzeCmd)
}

var analyzeCmd = &cobra.Command{
	Use:   "analyze",
	Short: "Analyze reactions.json with OpenAI and aggregate results",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runAnalyze(inFile, modelName, chunkSize)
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
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0644)
}

func writeCategoryCSV(path string, cats map[string]Category) error {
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

func analyzeChunk(ctx context.Context, cli *openai.Client, model string, reactions []Reaction) (ChunkResult, error) {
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
    { "tag": "snake_case_short_label", "description": "short explanation", "count": 0, "examples": ["short excerpt 1", "short excerpt 2"] }
  ],
  "sentiment": { "favor": 0, "oppose": 0, "mixed": 0, "neutral": 0 },
  "reasons": { "support": ["..."], "oppose": ["..."] },
  "suggestions": ["..."]
}

Guidelines:
- Identify distinct categories of ideas/arguments/concerns; use consistent snake_case tags.
- Count how many DISTINCT comments raise each category (not mentions).
- Sentiment = how many comments are favor/oppose/mixed/neutral overall.
- Include 1–3 short evidence excerpts per major category (trimmed).`

	user := fmt.Sprintf(`Here is the JSON array of comments (url, full_text):
%s

Produce the JSON object as specified above. Do not include any prose outside JSON.`, string(inputJSON))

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

func runAnalyze(file string, model string, chunkSize int) error {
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
	agg := Aggregate{
		Categories:    map[string]Category{},
		Sentiment:     Sentiment{},
		Reasons:       Reasons{},
		Suggestions:   []string{},
		TotalComments: len(reactions),
	}

	ctx := context.Background()
	for i, p := range parts {
		log.Printf("Analyzing chunk %d/%d (%d comments)...", i+1, len(parts), len(p))
		res, err := analyzeChunk(ctx, cli, model, p)
		if err != nil {
			return fmt.Errorf("chunk %d failed: %w", i+1, err)
		}
		mergeResults(&agg, res)
	}

	recomputePercentages(&agg.Sentiment)
	if err := writeJSON("analysis_aggregated.json", agg); err != nil {
		return err
	}
	if err := writeCategoryCSV("category_counts.csv", agg.Categories); err != nil {
		return err
	}
	if err := writeSentimentCSV("sentiment_counts.csv", agg.Sentiment); err != nil {
		return err
	}

	log.Printf("Done.\n- analysis_aggregated.json\n- category_counts.csv\n- sentiment_counts.csv")
	return nil
}
