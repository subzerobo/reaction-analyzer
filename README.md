# Internetconsultatie Reaction Analyzer

A Go CLI that downloads public reactions from the Dutch **Internetconsultatie** website and analyzes them with OpenAI to extract **categories**, **sentiment**, **reasons for/against**, and **suggestions**. It can also generate **PNG charts** and a polished **HTML/PDF report**.

---

## Features

* **Scrape reactions** (title, place, date, URL, full text) from a consultation listing into `reactions.json`.
* **Analyze at scale** in chunks via OpenAI, producing:

    * `analysis_aggregated.json` (totals & evidence)
    * `category_counts.csv`
    * `sentiment_counts.csv`
* **Generate charts locally** (PNG pies: top categories, sentiment counts/percentages).
* **Publish a full report** (HTML or base64→PDF), optionally AI-written from your analysis artifacts.
* Clean **Cobra** UX with commands: `download`, `analyze`, `report`. Binary name: `naturconsult`.

---

## Quickstart

### Prerequisites

* Go 1.21+ (recommended)
* An OpenAI API key exported as `OPENAI_API_KEY` (required for `analyze` and AI-generated `report`; `--no-ai` skips the latter).

```bash
git clone https://github.com/subzerobo/reaction-analyzer.git
cd reaction-analyzer
go build -o naturconsult .
```

> The CLI root is named **naturconsult**. Run without args to see the help.

---

## End-to-End Workflow

1. **Download reactions** from the consultation list:

```bash
./naturconsult download \
  --start "https://www.internetconsultatie.nl/naturalisatietermijn/reacties" \
  --out reactions.json \
  --sleep 500ms
```

Outputs `reactions.json` with fields `title, author, place, date, url, full_text`.

2. **Analyze** with OpenAI (chunked):

```bash
export OPENAI_API_KEY=sk-...
./naturconsult analyze \
  --file reactions.json \
  --model gpt-4o-mini \
  --chunk 30
```

Creates:

* `analysis_aggregated.json`
* `category_counts.csv`
* `sentiment_counts.csv`

3. **Generate charts + report**:

```bash
# Charts only (no AI):
./naturconsult report --no-ai \
  --agg analysis_aggregated.json \
  --cats category_counts.csv \
  --sent sentiment_counts.csv \
  --charts-dir charts \
  --top 15

# Full AI report (HTML)
./naturconsult report \
  --agg analysis_aggregated.json \
  --cats category_counts.csv \
  --sent sentiment_counts.csv \
  --format html \
  --out report.html \
  --model gpt-4o-mini

# Full AI report (PDF written from base64)
./naturconsult report \
  --format pdf \
  --out report.pdf
```

* Always generates PNG charts locally (pies with external legends).
* If `--no-ai` is **not** set, writes an HTML or PDF report (base64 decoded).

---

## Commands & Flags

### `download`

Scrapes listing pages and follows item links to collect the full quoted reaction text.

**Flags**:

* `--start` (string): listing URL (default: naturálisatie term link used in examples)
* `--out` (string): path to write JSON (`reactions.json`)
* `--sleep` (duration): polite delay between pages (e.g., `500ms`)

### `analyze`

Chunks reactions and asks OpenAI to return **strict JSON** containing category counts, sentiment, reasons, and suggestions. Results are merged and written to files.

**Flags**:

* `--file` (string): path to `reactions.json`
* `--model` (string): OpenAI model (default `gpt-4o-mini`)
* `--chunk` (int): reactions per request (default `30`)
  Requires `OPENAI_API_KEY`. Outputs the three analysis files listed above.

**Data model** (excerpt):

```go
type Aggregate struct {
  Categories    map[string]Category
  Sentiment     Sentiment
  Reasons       Reasons
  Suggestions   []string
  TotalComments int
}
```

Includes per-category counts, sentiment totals + percentages, and example excerpts.

### `report`

* Loads the aggregated JSON and CSV(s)
* **Always** produces charts (`charts/…png`)
* Optionally calls OpenAI to generate a full HTML or PDF report (set `--format`)
  If `OPENAI_API_KEY` is missing and `--no-ai` is not set, it errors.

**Flags**:

* Inputs: `--agg`, `--cats`, `--sent`
* Output: `--out`, `--format html|pdf`, `--model`
* Charts: `--charts-dir`, `--top`, `--no-ai`
* Chart styling:
  `--chart-width`, `--chart-height`, `--legend-width`,
  `--chart-slice-labels`, `--chart-title-pt`, `--chart-label-pt`

---

## Output Files

* `reactions.json`: raw scraped data with full quoted text where available.
* `analysis_aggregated.json`: merged categories/sentiment/reasons/suggestions with totals & percentages.
* `category_counts.csv`: `category_tag,count` sorted by count.
* `sentiment_counts.csv`: favor/oppose/mixed/neutral counts.
* `charts/`:

    * `categories_topN.png`
    * `categories_share_topN.png`
    * `sentiment_counts.png`
    * `sentiment_percentages.png`
* `report.html` or `report.pdf` (if AI report requested).

---

## How It Works (High Level)

1. **Scraper** navigates the paginated list, parses items, resolves the next page, and fetches quoted text blocks, normalizing them to plain text.
2. **Analyzer** sends reaction chunks (URL + full_text) to OpenAI with strict JSON response formatting; then merges & deduplicates categories, reasons, and suggestions across chunks; recomputes sentiment percentages.
3. **Reporter** loads artifacts, renders pie charts (with external legends) via `go-chart`, and (optionally) prompts OpenAI to produce a styled HTML or base64-PDF report.

---

## Environment Variables

* `OPENAI_API_KEY`: required for `analyze` and `report` (unless `--no-ai`).

---

## Build / Install

```bash
# Build locally
go build -o naturconsult .

# Or install to GOPATH/bin
go install ./...
```

> The Cobra root command/app name is `naturconsult`.

---

## Troubleshooting

* **`please set OPENAI_API_KEY`** during `analyze`
  → Export your key: `export OPENAI_API_KEY=...`
* **Report generation fails without key**
  → Use `--no-ai` (charts only) **or** set `OPENAI_API_KEY`.
* **Very small PDF size (< ~5KB)**
  → The tool safeguards against truncated base64→PDF; try `--format html` or a larger-context model.

---

## Data Contracts (for integrators)

* **Category**: `tag, description, count, examples[]`
* **Sentiment**: `favor, oppose, mixed, neutral, percentages{}`
* **Aggregate**: `categories{}, sentiment, reasons{support[], oppose[]}, suggestions[], total_comments`
  Defined in `models.go`.

---

## License

MIT (or your choice). Add a `LICENSE` file at the repo root.

---

## Acknowledgements

* Built with Cobra. CLI root: `naturconsult`.
* Charts via `go-chart` with custom legend composition.

---

> Questions or ideas? Open an issue or PR.
