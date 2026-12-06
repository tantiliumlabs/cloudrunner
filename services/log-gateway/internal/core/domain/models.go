package domain

import "time"

type LogLine struct {
	Timestamp time.Time `json:"timestamp"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	Labels    map[string]string `json:"labels,omitempty"`
}

type LogPattern struct {
	Pattern   string `json:"pattern"`
	Count     int    `json:"count"`
	FirstSeen string `json:"first_seen"`
	LastSeen  string `json:"last_seen"`
	Level     string `json:"level"`
}

type LogSearchResult struct {
	Lines []LogLine `json:"lines"`
	Total int       `json:"total"`
}

type LogPatternResult struct {
	Patterns []LogPattern `json:"patterns"`
}
