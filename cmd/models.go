package cmd

// -----------------------------------------------------------------------------
// Data models (must match analyze outputs)
// -----------------------------------------------------------------------------

type Category struct {
	Tag         string   `json:"tag"`
	Description string   `json:"description"`
	Count       int      `json:"count"`
	Examples    []string `json:"examples,omitempty"`
}

type Sentiment struct {
	Favor       int                `json:"favor"`
	Oppose      int                `json:"oppose"`
	Mixed       int                `json:"mixed"`
	Neutral     int                `json:"neutral"`
	Percentages map[string]float64 `json:"percentages,omitempty"`
}

type Reasons struct {
	Support []string `json:"support"`
	Oppose  []string `json:"oppose"`
}

type Aggregate struct {
	Categories    map[string]Category `json:"categories"`
	Sentiment     Sentiment           `json:"sentiment"`
	Reasons       Reasons             `json:"reasons"`
	Suggestions   []string            `json:"suggestions"`
	TotalComments int                 `json:"total_comments"`
}

type ChunkResult struct {
	Categories  []Category `json:"categories"`
	Sentiment   Sentiment  `json:"sentiment"`
	Reasons     Reasons    `json:"reasons"`
	Suggestions []string   `json:"suggestions"`
}
