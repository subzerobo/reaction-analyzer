package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"github.com/spf13/cobra"
	chart "github.com/wcharczuk/go-chart/v2"
	"github.com/wcharczuk/go-chart/v2/drawing"
)

// -----------------------------------------------------------------------------
// Flags
// -----------------------------------------------------------------------------

var (
	reportAggPath  string
	reportCatPath  string
	reportSentPath string
	reportOutPath  string
	reportFormat   string // "html" or "pdf"
	reportModel    string

	// Charts
	chartDir string
	topN     int
	noAI     bool

	// Chart config (override defaults via flags)
	flagChartWidthPX   int
	flagChartHeightPX  int
	flagLegendWidthPX  int
	flagShowSliceLabel bool
	flagTitlePt        float64
	flagLabelPt        float64
)

// Defaults for chart styling
var defaultColors = []color.NRGBA{
	{R: 52, G: 152, B: 219, A: 255},  // blue
	{R: 46, G: 204, B: 113, A: 255},  // green
	{R: 231, G: 76, B: 60, A: 255},   // red
	{R: 155, G: 89, B: 182, A: 255},  // purple
	{R: 241, G: 196, B: 15, A: 255},  // yellow
	{R: 230, G: 126, B: 34, A: 255},  // orange
	{R: 26, G: 188, B: 156, A: 255},  // teal
	{R: 149, G: 165, B: 166, A: 255}, // gray
	{R: 52, G: 73, B: 94, A: 255},    // dark
	{R: 243, G: 156, B: 18, A: 255},  // amber
}

const (
	defaultChartWidthPX   = 1000
	defaultChartHeightPX  = 700
	defaultLegendWidthPX  = 320
	defaultTitlePt        = 20
	defaultLabelPt        = 12
	defaultShowSliceLabel = true
)

func init() {
	reportCmd.Flags().StringVar(&reportAggPath, "agg", "analysis_aggregated.json", "path to analysis_aggregated.json")
	reportCmd.Flags().StringVar(&reportCatPath, "cats", "category_counts.csv", "path to category_counts.csv")
	reportCmd.Flags().StringVar(&reportSentPath, "sent", "sentiment_counts.csv", "path to sentiment_counts.csv")
	reportCmd.Flags().StringVar(&reportOutPath, "out", "", "output path (default: report.html or report.pdf)")
	reportCmd.Flags().StringVar(&reportFormat, "format", "html", "report format: html | pdf")
	reportCmd.Flags().StringVar(&reportModel, "model", "gpt-4o-mini", "OpenAI model for report generation")

	// Charts
	reportCmd.Flags().StringVar(&chartDir, "charts-dir", "charts", "directory to write PNG charts")
	reportCmd.Flags().IntVar(&topN, "top", 15, "top N categories to chart")
	reportCmd.Flags().BoolVar(&noAI, "no-ai", false, "skip GPT; only build PNG charts")

	// Chart config flags
	reportCmd.Flags().IntVar(&flagChartWidthPX, "chart-width", defaultChartWidthPX, "pie chart width (px)")
	reportCmd.Flags().IntVar(&flagChartHeightPX, "chart-height", defaultChartHeightPX, "pie chart height (px)")
	reportCmd.Flags().IntVar(&flagLegendWidthPX, "legend-width", defaultLegendWidthPX, "legend panel width (px)")
	reportCmd.Flags().BoolVar(&flagShowSliceLabel, "chart-slice-labels", defaultShowSliceLabel, "show labels on slices")
	reportCmd.Flags().Float64Var(&flagTitlePt, "chart-title-pt", defaultTitlePt, "title font size (pt)")
	reportCmd.Flags().Float64Var(&flagLabelPt, "chart-label-pt", defaultLabelPt, "slice label font size (pt)")

	rootCmd.AddCommand(reportCmd)
}

var reportCmd = &cobra.Command{
	Use:   "report",
	Short: "Produce a full report from aggregated analysis; also generates PNG charts locally",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runReport(reportAggPath, reportCatPath, reportSentPath, reportOutPath, reportFormat, reportModel, chartDir, topN, noAI)
	},
}

// -----------------------------------------------------------------------------
// File helpers
// -----------------------------------------------------------------------------

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0644)
}

// -----------------------------------------------------------------------------
// Load inputs
// -----------------------------------------------------------------------------

func loadAggregate(path string) (Aggregate, error) {
	var agg Aggregate
	b, err := readFile(path)
	if err != nil {
		return agg, err
	}
	if err := json.Unmarshal(b, &agg); err != nil {
		return agg, err
	}
	return agg, nil
}

func loadSentimentCSV(path string) (map[string]int, error) {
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
	if len(rows) < 2 {
		return nil, fmt.Errorf("sentiment csv missing data")
	}
	out := map[string]int{}
	for i := 1; i < len(rows); i++ {
		if len(rows[i]) < 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(rows[i][0]))
		var v int
		fmt.Sscanf(rows[i][1], "%d", &v)
		out[k] = v
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// TopN helpers
// -----------------------------------------------------------------------------

func topNFromCategories(agg Aggregate, n int) ([]string, []float64, []float64) {
	type kv struct {
		tag   string
		count int
	}
	var arr []kv
	for tag, c := range agg.Categories {
		arr = append(arr, kv{tag: tag, count: c.Count})
	}
	sort.Slice(arr, func(i, j int) bool { return arr[i].count > arr[j].count })
	if n > 0 && len(arr) > n {
		arr = arr[:n]
	}
	labels := make([]string, len(arr))
	counts := make([]float64, len(arr))
	shares := make([]float64, len(arr))
	total := float64(maxInt(1, agg.TotalComments))
	for i, kv := range arr {
		labels[i] = kv.tag
		counts[i] = float64(kv.count)
		shares[i] = (float64(kv.count) / total) * 100.0
	}
	return labels, counts, shares
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// -----------------------------------------------------------------------------
// Legend + Pie rendering helpers (go-chart)
// -----------------------------------------------------------------------------

// renderPieToImage creates an image.Image of the pie (WITHOUT legend)
func renderPieToImage(title string, labels []string, values []float64) (image.Image, error) {
	if len(labels) == 0 || len(values) == 0 {
		return nil, fmt.Errorf("empty data for pie chart")
	}
	total := 0.0
	for _, v := range values {
		total += v
	}
	if total <= 0 {
		return nil, fmt.Errorf("non-positive total for pie chart")
	}

	pieValues := make([]chart.Value, len(values))
	for i := range values {
		lbl := labels[i]
		if len(lbl) > 40 {
			lbl = lbl[:37] + "..."
		}
		pct := values[i] / total * 100.0
		sColor := defaultColors[i%len(defaultColors)]
		sliceColor := drawing.ColorFromAlphaMixedRGBA(uint32(sColor.R), uint32(sColor.G), uint32(sColor.B), uint32(sColor.A))

		labelText := lbl
		if flagShowSliceLabel {
			labelText = fmt.Sprintf("%s (%.1f%%)", lbl, pct)
		}

		pieValues[i] = chart.Value{
			Value: values[i],
			Label: labelText,
			Style: chart.Style{
				FillColor: sliceColor,
			},
		}
	}

	pie := chart.PieChart{
		Width:  flagChartWidthPX,
		Height: flagChartHeightPX,
		Title:  title,
		TitleStyle: chart.Style{
			FontSize: flagTitlePt,
		},
		Values: pieValues,
	}

	var buf bytes.Buffer
	if err := pie.Render(chart.PNG, &buf); err != nil {
		return nil, err
	}
	img, err := png.Decode(&buf)
	if err != nil {
		return nil, err
	}
	return img, nil
}

// renderLegendToImage builds a small chart that only renders a legend using dummy series.
// Each dummy series has the desired color and label; we then render just the legend element.
func renderLegendToImage(labels []string) (image.Image, error) {
	lc := chart.Chart{
		Width:  flagLegendWidthPX,
		Height: flagChartHeightPX,
		Background: chart.Style{
			FillColor: drawing.Color{R: 255, G: 255, B: 255, A: 255},
		},
		// Hide axes; we only want the legend
		XAxis: chart.HideXAxis(),
		YAxis: chart.HideYAxis(),
	}

	// Build dummy series; IMPORTANT: give two distinct points to avoid zero-range errors.
	for i, lab := range labels {
		sColor := defaultColors[i%len(defaultColors)]
		c := drawing.ColorFromAlphaMixedRGBA(uint32(sColor.R), uint32(sColor.G), uint32(sColor.B), uint32(sColor.A))

		lc.Series = append(lc.Series, chart.ContinuousSeries{
			Name:    lab,
			XValues: []float64{0, 1},                       // distinct values => non-zero range
			YValues: []float64{float64(i), float64(i) + 1}, // also distinct
			Style: chart.Style{
				StrokeColor: c,
				FillColor:   c,
			},
		})
	}

	// Only render the legend element in this chart
	lc.Elements = []chart.Renderable{
		chart.Legend(&lc),
	}

	var buf bytes.Buffer
	if err := lc.Render(chart.PNG, &buf); err != nil {
		return nil, err
	}
	img, err := png.Decode(&buf)
	if err != nil {
		return nil, err
	}
	return img, nil
}

// composeSideBySide takes the pie image (left) and legend image (right) and writes one PNG.
func composeSideBySide(pieImg, legendImg image.Image, outPath string) error {
	totalW := pieImg.Bounds().Dx() + legendImg.Bounds().Dx()
	totalH := maxInt(pieImg.Bounds().Dy(), legendImg.Bounds().Dy())

	dst := image.NewRGBA(image.Rect(0, 0, totalW, totalH))
	white := image.NewUniform(color.White)
	draw.Draw(dst, dst.Bounds(), white, image.Point{}, draw.Src)

	// draw pie at (0,0)
	draw.Draw(dst, image.Rect(0, 0, pieImg.Bounds().Dx(), pieImg.Bounds().Dy()), pieImg, image.Point{}, draw.Over)
	// draw legend to the right
	legendX := pieImg.Bounds().Dx()
	draw.Draw(dst, image.Rect(legendX, 0, legendX+legendImg.Bounds().Dx(), legendImg.Bounds().Dy()), legendImg, image.Point{}, draw.Over)

	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, dst)
}

// renderPieWithExternalLegend renders pie + legend (outside) into one PNG.
func renderPiePNG(title string, labels []string, values []float64, filename string) error {
	if len(labels) == 0 || len(values) == 0 {
		return fmt.Errorf("empty data for pie chart")
	}
	pieImg, err := renderPieToImage(title, labels, values)
	if err != nil {
		return err
	}
	// Legend labels: use the raw labels (not truncated+percent) for the legend
	legImg, err := renderLegendToImage(labels)
	if err != nil {
		return err
	}
	return composeSideBySide(pieImg, legImg, filename)
}

// -----------------------------------------------------------------------------
// Chart generation (PNG)
// -----------------------------------------------------------------------------

func ensureDir(path string) error {
	return os.MkdirAll(path, 0755)
}

func generateCharts(agg Aggregate, sentCSV string, outDir string, topN int) error {
	if err := ensureDir(outDir); err != nil {
		return err
	}

	// 1) Top-N categories (counts and share) — pies with external legends
	catLabels, catCounts, catShares := topNFromCategories(agg, topN)
	if len(catLabels) > 0 {
		if err := renderPiePNG("Top Categories (by count)", catLabels, catCounts, filepath.Join(outDir, "categories_topN.png")); err != nil {
			return err
		}
		if err := renderPiePNG("Top Categories (share % of total)", catLabels, catShares, filepath.Join(outDir, "categories_share_topN.png")); err != nil {
			return err
		}
	}

	// 2) Sentiment pies
	sentCounts := map[string]int{
		"favor":   agg.Sentiment.Favor,
		"oppose":  agg.Sentiment.Oppose,
		"mixed":   agg.Sentiment.Mixed,
		"neutral": agg.Sentiment.Neutral,
	}
	// Fallback to CSV if needed
	if sentCounts["favor"]+sentCounts["oppose"]+sentCounts["mixed"]+sentCounts["neutral"] == 0 && sentCSV != "" {
		if m, err := loadSentimentCSV(sentCSV); err == nil {
			sentCounts = m
		}
	}

	sOrder := []string{"favor", "oppose", "mixed", "neutral"}
	sLabels := make([]string, 0, 4)
	sValues := make([]float64, 0, 4)
	total := 0
	for _, k := range sOrder {
		v := sentCounts[k]
		sLabels = append(sLabels, strings.Title(k))
		sValues = append(sValues, float64(v))
		total += v
	}
	if total > 0 {
		if err := renderPiePNG("Sentiment Breakdown (counts)", sLabels, sValues, filepath.Join(outDir, "sentiment_counts.png")); err != nil {
			return err
		}
		pctVals := make([]float64, len(sValues))
		den := math.Max(1, float64(total))
		for i, v := range sValues {
			pctVals[i] = v / den * 100.0
		}
		if err := renderPiePNG("Sentiment Breakdown (percentages)", sLabels, pctVals, filepath.Join(outDir, "sentiment_percentages.png")); err != nil {
			return err
		}
	}

	log.Printf("Charts written to %s", outDir)
	return nil
}

// -----------------------------------------------------------------------------
// Report via GPT (optional)
// -----------------------------------------------------------------------------

func runReport(aggPath, catsPath, sentPath, outPath, format, model, chartsDir string, topN int, noAI bool) error {
	// Load data once (for charts + prompt)
	agg, err := loadAggregate(aggPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", aggPath, err)
	}
	catsB, err := readFile(catsPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", catsPath, err)
	}
	_ = catsB // kept for prompt completeness

	// Always generate charts locally
	if err := generateCharts(agg, sentPath, chartsDir, topN); err != nil {
		return fmt.Errorf("charts: %w", err)
	}
	if noAI {
		log.Printf("Skipping AI report generation (--no-ai). Charts done.")
		return nil
	}

	// If AI report requested
	apiKey := os.Getenv("OPENAI_API_KEY")
	if apiKey == "" {
		return fmt.Errorf("please set OPENAI_API_KEY or use --no-ai")
	}
	cli := openai.NewClient(apiKey)

	// Derive output name if not provided
	if outPath == "" {
		switch strings.ToLower(format) {
		case "pdf":
			outPath = "report.pdf"
		default:
			outPath = "report.html"
		}
	}

	aggB, _ := json.MarshalIndent(agg, "", "  ")
	sentB, err := readFile(sentPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", sentPath, err)
	}

	sys := `You are a senior policy report writer and designer. Create a polished, publication-ready report from the provided analysis artifacts about public comments on the Dutch proposal to extend the naturalisation term to 10 years.`

	commonInstr := `
Report requirements:
- Title page: “Public Feedback Analysis – Dutch Naturalisation Term Extension (10 Years)”, current date, and “Prepared for Ali”.
- Executive Summary: 5–7 bullet highlights with key numbers.
- Dataset & Methodology: briefly describe the inputs (aggregated JSON + two CSVs), note comments largely Dutch, and caveats.
- Overall Sentiment: counts and percentages; include a simple horizontal bar visualization (use native HTML/CSS if HTML; if PDF, embed as vector/shape).
- Top Categories: a table (Top 10–15) with Tag, Count, Share (% of total), One-line explanation.
- Reasons For / Against: two columns of concise bullets.
- Suggestions: grouped, deduplicated, actionable bullets.
- Evidence Appendix: for the top categories, include up to 2 short excerpts (10–30 words) from examples.
- Conclusions & Policy Implications: 4–6 bullets.
- Consistent typography and page numbers. Clear section headings and spacing.
- Keep tags in snake_case in tables; prose can use normal case.

Be factual and concise; do not fabricate numbers—use those implied by the inputs.`

	htmlInstr := `
OUTPUT FORMAT: Return ONLY a self-contained HTML document (<!doctype html> … </html>) with embedded styles (no external resources). Do not include code fences. No extra commentary—HTML only.`

	pdfInstr := `
OUTPUT FORMAT: Return ONLY the raw base64 of a single PDF file (no code fences, no prefix/suffix text). The PDF must be directly decodable from base64. Ensure the whole document is present.`

	payload := map[string]string{
		"analysis_aggregated.json": string(aggB),
		"category_counts.csv":      string(catsB),
		"sentiment_counts.csv":     string(sentB),
		// Inform that we also produced local PNG charts (paths noted):
		"charts_dir": chartsDir,
	}
	payloadJSON := mustJSON(payload)

	var formatInstr string
	switch strings.ToLower(format) {
	case "pdf":
		formatInstr = pdfInstr
	default:
		formatInstr = htmlInstr
	}

	user := fmt.Sprintf(`Inputs (three files, inline as strings):
%s

Additionally, static PNG charts have been generated locally in the "%s" folder: 
- categories_topN.png
- categories_share_topN.png
- sentiment_counts.png
- sentiment_percentages.png

%s
`, payloadJSON, chartsDir, commonInstr+formatInstr)

	req := openai.ChatCompletionRequest{
		Model:       model,
		Temperature: 0.2,
		Messages: []openai.ChatCompletionMessage{
			{Role: openai.ChatMessageRoleSystem, Content: sys},
			{Role: openai.ChatMessageRoleUser, Content: user},
		},
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := cli.CreateChatCompletion(context.Background(), req)
		if err == nil {
			content := strings.TrimSpace(resp.Choices[0].Message.Content)
			switch strings.ToLower(format) {
			case "pdf":
				if err := writeBase64PDF(outPath, content); err != nil {
					return fmt.Errorf("failed writing pdf: %w", err)
				}
			default:
				if err := writeFile(outPath, []byte(content)); err != nil {
					return fmt.Errorf("failed writing html: %w", err)
				}
			}
			log.Printf("Report written to %s", outPath)
			return nil
		}
		lastErr = err
		time.Sleep(time.Duration(1+attempt) * time.Second)
	}
	return lastErr
}

func writeBase64PDF(path, base64Data string) error {
	base64Data = strings.TrimSpace(base64Data)
	base64Data = strings.TrimPrefix(base64Data, "```")
	base64Data = strings.TrimSuffix(base64Data, "```")
	base64Data = strings.TrimPrefix(base64Data, "```base64")
	base64Data = strings.TrimPrefix(base64Data, "```pdf")

	decoder := base64.NewDecoder(base64.StdEncoding, strings.NewReader(base64Data))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, decoder); err != nil {
		return err
	}
	info, _ := f.Stat()
	if info.Size() < 5*1024 {
		return fmt.Errorf("PDF seems too small (%d bytes) — generation may have truncated; try --format html or a larger-context model", info.Size())
	}
	return nil
}

func mustJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return string(b)
}
