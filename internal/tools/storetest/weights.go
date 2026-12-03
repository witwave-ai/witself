package main

import (
	_ "embed"
	"strconv"
	"strings"
)

const (
	defaultStoreWeight = 1000 // minimum fallback, in milliseconds
	storeWeightsFile   = "internal/tools/storetest/store-weights.tsv"
)

//go:embed store-weights.tsv
var storeWeightsData string

func measuredStoreWeights() (map[string]int, error) {
	weights := make(map[string]int)
	for i, line := range strings.Split(storeWeightsData, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, found := strings.Cut(line, "\t")
		weight, err := strconv.Atoi(value)
		if !found || !listName.MatchString(name) || err != nil || weight < 0 {
			return nil, failf("invalid measured weight on line %d", i+1)
		}
		if _, exists := weights[name]; exists {
			return nil, failf("duplicate measured weight on line %d", i+1)
		}
		weights[name] = weight
	}
	return weights, nil
}
