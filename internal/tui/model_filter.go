package tui

import (
	"sort"
	"strings"
)

// FilterModelOptions narrows the model picker to the options a fuzzy query
// matches against "provider/model". An empty query returns every option in its
// original order; better matches rank first, ties keep their original order.
func FilterModelOptions(options []ModelOption, query string) []ModelOption {
	trimmed := strings.ToLower(strings.TrimSpace(query))
	if trimmed == "" {
		return options
	}
	type scoredOption struct {
		option ModelOption
		score  int
		index  int
	}
	matches := make([]scoredOption, 0, len(options))
	for idx, option := range options {
		full := strings.ToLower(option.Provider + "/" + option.Model)
		score := fuzzyScore(trimmed, full)
		if score == 0 {
			continue
		}
		matches = append(matches, scoredOption{option: option, score: score, index: idx})
	}
	sort.SliceStable(matches, func(left int, right int) bool {
		if matches[left].score != matches[right].score {
			return matches[left].score > matches[right].score
		}
		return matches[left].index < matches[right].index
	})
	filtered := make([]ModelOption, len(matches))
	for idx := range matches {
		filtered[idx] = matches[idx].option
	}
	return filtered
}

// fuzzyScore ranks a query against a lowercase candidate: 3 for a model-name
// or full-string prefix, 2 for a substring, 1 for a subsequence, 0 for a miss.
func fuzzyScore(query string, candidate string) int {
	model := candidate
	if slash := strings.LastIndex(candidate, "/"); slash >= 0 {
		model = candidate[slash+1:]
	}
	switch {
	case strings.HasPrefix(candidate, query) || strings.HasPrefix(model, query):
		return 3
	case strings.Contains(candidate, query):
		return 2
	case isSubsequence(query, candidate):
		return 1
	}
	return 0
}
