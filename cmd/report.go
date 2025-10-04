package cmd

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"github.com/spf13/cobra"
)

var (
	// input/output roots (all relative to --workdir)
	rWorkdir             string
	reportModel          string
	flagPublish          bool   // if true, atomically flip data/current -> workdir when done
	publishRoot          string // root under which current symlink lives (default: data)
	reportDualRel        = "analysis_dual.json"
	reportCatCombinedRel = "category_counts_combined.csv"
	reportCatRawRel      = "category_counts_raw.csv"
	reportSentCountsRel  = "sentiment_counts.csv"
	reportOutRelDir      = "report_sections"
)

func init() {
	reportCmd.Flags().StringVar(&rWorkdir, "workdir", "data/releases/local", "directory to read inputs and write sections")
	reportCmd.Flags().StringVar(&reportModel, "model", "gpt-4o-mini", "OpenAI model for report generation")
	reportCmd.Flags().BoolVar(&flagPublish, "publish", true, "atomically publish this workdir to data/current after success")
	reportCmd.Flags().StringVar(&publishRoot, "publish-root", "data", "base directory containing the 'current' symlink")
	rootCmd.AddCommand(reportCmd)
}

var reportCmd = &cobra.Command{
	Use:   "report",
	Short: "Generate an AI-written report split into multiple .txt sections from dual+categories+sentiments files (no charts)",
	RunE: func(cmd *cobra.Command, args []string) error {
		dual := filepath.Join(rWorkdir, reportDualRel)
		cc := filepath.Join(rWorkdir, reportCatCombinedRel)
		cr := filepath.Join(rWorkdir, reportCatRawRel)
		s := filepath.Join(rWorkdir, reportSentCountsRel)
		out := filepath.Join(rWorkdir, reportOutRelDir)
		if err := runReport(dual, cc, cr, s, out, reportModel); err != nil {
			return err
		}
		// Create last_update.txt inside report_sections (as requested)
		if err := os.MkdirAll(out, 0o755); err != nil {
			return err
		}
		amsterdam, _ := time.LoadLocation("Europe/Amsterdam")
		now := time.Now().In(amsterdam).Format("2006-01-02 15:04:05 MST")
		if err := os.WriteFile(filepath.Join(out, "last_update.txt"), []byte(now+"\n"), 0o644); err != nil {
			return fmt.Errorf("write last_update.txt: %w", err)
		}

		// Atomically publish by swapping data/current symlink to this workdir
		if flagPublish {
			if err := publishWorkdir(publishRoot, rWorkdir); err != nil {
				return fmt.Errorf("publish: %w", err)
			}
			log.Printf("Published %s -> %s/current", rWorkdir, publishRoot)
		}
		return nil
	},
}

var sectionFiles = []struct {
	Key  string
	File string
}{
	{"executive_summary", "01_executive_summary.txt"},
	{"dataset_and_methodology", "02_dataset_and_methodology.txt"},
	{"reasons_for", "03_reasons_for.txt"},
	{"reasons_against", "04_reasons_against.txt"},
	{"suggestions", "05_suggestions.txt"},
	{"evidence_appendix", "06_evidence_appendix.txt"},
	{"conclusions_policy_implications", "07_conclusions_and_policy_implications.txt"},
}

func mustJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return string(b)
}

func writeString(path, s string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.TrimSpace(s)+"\n"), 0o644)
}

func readFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func loadCountsCSV(path string) ([][2]string, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	text := strings.TrimSpace(string(raw))
	r := csv.NewReader(strings.NewReader(text))
	rows, err := r.ReadAll()
	if err != nil {
		return nil, "", err
	}

	start := 0
	if len(rows) > 0 && len(rows[0]) >= 2 &&
		strings.EqualFold(strings.TrimSpace(rows[0][0]), "category_tag") &&
		strings.EqualFold(strings.TrimSpace(rows[0][1]), "count") {
		start = 1
	}

	var out [][2]string
	for i := start; i < len(rows); i++ {
		if len(rows[i]) < 2 {
			continue
		}
		tag := strings.TrimSpace(rows[i][0])
		cnt := strings.TrimSpace(rows[i][1])
		if tag == "" || cnt == "" {
			continue
		}
		out = append(out, [2]string{tag, cnt})
	}

	type pair struct {
		tag string
		cnt int
		raw [2]string
	}
	var pairs []pair
	for _, p := range out {
		var iv int
		fmt.Sscanf(p[1], "%d", &iv)
		pairs = append(pairs, pair{tag: p[0], cnt: iv, raw: p})
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].cnt > pairs[j].cnt })
	out = out[:0]
	for _, p := range pairs {
		out = append(out, p.raw)
	}

	return out, text, nil
}

func runReport(dualPath, catCombinedPath, catRawPath, sentCountsPath, outDir, model string) error {
	dualStr, err := readFile(dualPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", dualPath, err)
	}
	combinedPairs, combinedCSV, err := loadCountsCSV(catCombinedPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", catCombinedPath, err)
	}
	rawPairs, rawCSV, err := loadCountsCSV(catRawPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", catRawPath, err)
	}
	sentStr, err := readFile(sentCountsPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", sentCountsPath, err)
	}

	type topCat struct {
		Tag   string `json:"tag"`
		Count string `json:"count"`
		Rank  int    `json:"rank"`
	}
	var topCombined []topCat
	for i, p := range combinedPairs {
		if i >= 20 {
			break
		}
		topCombined = append(topCombined, topCat{Tag: p[0], Count: p[1], Rank: i + 1})
	}
	var topRaw []topCat
	for i, p := range rawPairs {
		if i >= 40 {
			break
		}
		topRaw = append(topRaw, topCat{Tag: p[0], Count: p[1], Rank: i + 1})
	}

	payload := map[string]any{
		"analysis_dual.json":           json.RawMessage(dualStr),
		"category_counts_combined.csv": combinedCSV,
		"category_counts_combined_top": topCombined,
		"category_counts_raw.csv":      rawCSV,
		"category_counts_raw_top":      topRaw,
		"sentiment_counts.csv":         sentStr,
	}
	payloadJSON := mustJSON(payload)

	apiKey := os.Getenv("OPENAI_API_KEY")
	if apiKey == "" {
		return fmt.Errorf("please set OPENAI_API_KEY")
	}
	cli := openai.NewClient(apiKey)

	sys := `You are a senior policy report writer and editor.
Return a JSON object with the required keys only. Be factual and avoid speculation.`

	user := fmt.Sprintf(`
Inputs (JSON payload):
%s

TASK:
Return ONE JSON object with EXACTLY these keys:

{
  "executive_summary": "3–7 bullets; crisp, quantitative where possible.",
  "dataset_and_methodology": "Plain text...",
  "reasons_for": ["..."],
  "reasons_against": ["..."],
  "suggestions": ["..."],
  "evidence_appendix": "...",
  "conclusions_policy_implications": ["..."]
}`, payloadJSON)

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

	var content string
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := cli.CreateChatCompletion(context.Background(), req)
		if err == nil {
			content = strings.TrimSpace(resp.Choices[0].Message.Content)
			break
		}
		lastErr = err
		time.Sleep(time.Duration(1+attempt) * time.Second)
	}
	if content == "" && lastErr != nil {
		return lastErr
	}

	var sections map[string]any
	if err := json.Unmarshal([]byte(content), &sections); err != nil {
		clean := strings.TrimPrefix(content, "```json")
		clean = strings.TrimPrefix(clean, "```")
		clean = strings.TrimSuffix(clean, "```")
		if err2 := json.Unmarshal([]byte(strings.TrimSpace(clean)), &sections); err2 != nil {
			return fmt.Errorf("failed to parse model JSON: %v\npayload: %s", err2, content)
		}
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	for _, sf := range sectionFiles {
		raw, ok := sections[sf.Key]
		if !ok {
			log.Printf("warning: section %q missing in model output", sf.Key)
			continue
		}
		var text string
		switch v := raw.(type) {
		case string:
			text = v
		case []any:
			var lines []string
			for _, it := range v {
				lines = append(lines, fmt.Sprintf("- %v", it))
			}
			text = strings.Join(lines, "\n")
		case map[string]any:
			b, _ := json.MarshalIndent(v, "", "  ")
			text = string(b)
		default:
			text = fmt.Sprint(v)
		}
		path := filepath.Join(outDir, sf.File)
		if err := writeString(path, text); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
		log.Printf("Wrote %s", path)
	}
	log.Printf("AI report sections written to %s", outDir)
	return nil
}

// publishWorkdir atomically points <publishRoot>/current to the given workdir using a symlink swap.
func publishWorkdir(publishRoot, workdir string) error {
	if err := os.MkdirAll(publishRoot, 0o755); err != nil {
		return err
	}
	tmpLink := filepath.Join(publishRoot, "current.tmp")
	finalLink := filepath.Join(publishRoot, "current")
	// Remove any stale tmp link
	_ = os.Remove(tmpLink)
	// Create symlink (use relative path if under publishRoot for nicer tree)
	target := workdir
	if rel, err := filepath.Rel(publishRoot, workdir); err == nil && !strings.HasPrefix(rel, "..") {
		target = rel
	}
	if err := os.Symlink(target, tmpLink); err != nil {
		return err
	}
	// Atomic rename to swap current → tmp
	return os.Rename(tmpLink, finalLink)
}
