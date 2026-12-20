package service

import (
	"slices"
	"testing"

	"github.com/fikohc/memelo/storage-service/entity"
)

func TestPickEvenly(t *testing.T) {
	cases := []struct {
		name  string
		items []int
		n     int
		want  []int
	}{
		{"fewer than n", []int{3}, 2, []int{3}},
		{"exactly n", []int{1, 4}, 2, []int{1, 4}},
		{"more than n: first and last", []int{0, 1, 2, 3, 4}, 2, []int{0, 4}},
		{"more than n: evenly spaced", []int{0, 1, 2, 3, 4, 5, 6}, 3, []int{0, 3, 6}},
		{"n = 1: middle", []int{2, 5, 7}, 1, []int{5}},
		{"none", nil, 2, nil},
		{"n = 0", []int{1, 2}, 0, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := pickEvenly(c.items, c.n); !slices.Equal(got, c.want) {
				t.Fatalf("pickEvenly(%v, %d) = %v, want %v", c.items, c.n, got, c.want)
			}
		})
	}
}

func TestMusicSliceIndexes(t *testing.T) {
	j := &entity.Job{Data: entity.JobData{
		Slices: []entity.JobSlice{{Number: 0}, {Number: 1}, {Number: 2}},
		ResultPerVideoSlices: []entity.ResultPerVideoSlice{
			{SliceNumber: 2, Result: entity.Result{HasMusic: true}},
			{SliceNumber: 0, Result: entity.Result{HasMusic: true}},
			{SliceNumber: 1},
		},
	}}
	if got := musicSliceIndexes(j); !slices.Equal(got, []int{0, 2}) {
		t.Fatalf("musicSliceIndexes = %v, want [0 2]", got)
	}
}
