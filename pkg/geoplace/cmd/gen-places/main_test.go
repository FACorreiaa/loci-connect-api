package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Rows as GeoNames has them (2026-12-23).
var (
	lisbon     = town{id: 1, name: "Lisbon", lat: 38.72509, lon: -9.1498, feature: "PPLC", country: "PT", admin: [4]string{"14", "1106"}, population: 517802}
	baixa      = town{id: 2, name: "Baixa", lat: 38.71139, lon: -9.13722, feature: "PPL", country: "PT", admin: [4]string{"14", "1106", "110665"}, population: 12765}
	almada     = town{id: 3, name: "Almada", lat: 38.679, lon: -9.1569, feature: "PPLA2", country: "PT", admin: [4]string{"19", "1503"}, population: 34008}
	barcelona  = town{id: 4, name: "Barcelona", lat: 41.38879, lon: 2.15899, feature: "PPLA", country: "ES", admin: [4]string{"56", "B", "08019"}, population: 1686208}
	hospitalet = town{id: 5, name: "L'Hospitalet de Llobregat", lat: 41.35967, lon: 2.10028, feature: "PPL", country: "ES", admin: [4]string{"56", "B", "08101"}, population: 257038}
)

func TestFoldDistricts(t *testing.T) {
	var got []string
	for _, x := range foldDistricts([]town{lisbon, baixa, almada, barcelona, hospitalet}) {
		got = append(got, x.name)
	}
	assert.Equal(t, []string{"Lisbon", "Almada", "Barcelona", "L'Hospitalet de Llobregat"}, got)
}

func TestReachKm(t *testing.T) {
	assert.InDelta(t, 6.4, reachKm(lisbon), 0.1)
	assert.InDelta(t, 0.5, reachKm(town{feature: "PPL", population: 600}), 0.001)
	assert.InDelta(t, 1, reachKm(town{feature: "PPLA2"}), 0.001, "a seat with no population on record")
	assert.InDelta(t, 30, reachKm(town{feature: "PPLC", population: 30_000_000}), 0.001)
}

func TestMarkOffBorder(t *testing.T) {
	square := func(west, south, east, north float64) [][][2]float64 {
		return [][][2]float64{{{west, south}, {east, south}, {east, north}, {west, north}, {west, south}}}
	}
	withHole := append(square(0, 0, 10, 10), square(4, 4, 6, 6)...)
	borders := []border{
		{Code: "AA", Area: area{Coordinates: [][][][2]float64{withHole, square(20, 0, 21, 1)}}},
		{Code: "BB", Area: area{Coordinates: [][][][2]float64{square(4, 4, 6, 6)}}},
	}
	towns := []town{
		{name: "inland", country: "AA", lat: 2, lon: 2},
		{name: "on the island", country: "AA", lat: 0.5, lon: 20.5},
		{name: "in the enclave", country: "BB", lat: 5, lon: 5},
		{name: "drawn in the enclave", country: "AA", lat: 5, lon: 5},
		{name: "drawn at sea", country: "AA", lat: 5, lon: 12},
		{name: "country without a border", country: "CC", lat: 2, lon: 2},
	}
	assert.Equal(t, 3, markOffBorder(towns, borders))
	var off []string
	for _, x := range towns {
		if x.offBorder {
			off = append(off, x.name)
		}
	}
	assert.Equal(t, []string{"drawn in the enclave", "drawn at sea", "country without a border"}, off)
}
