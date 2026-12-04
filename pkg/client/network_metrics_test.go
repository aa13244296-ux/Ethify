package client

import (
	"math"
	"testing"
)

func TestCalculateMedian(t *testing.T) {
	tests := []struct {
		input    []float64
		expected float64
	}{
		{[]float64{}, 0},
		{[]float64{15.0}, 15.0},
		{[]float64{30.0, 10.0, 20.0}, 20.0},
		{[]float64{10.0, 20.0, 30.0, 40.0}, 25.0},
		{[]float64{5.5, 9.2, 1.1, 7.8, 3.4}, 5.5},
	}

	for i, test := range tests {
		got := calculateMedian(test.input)
		if math.Abs(got-test.expected) > 0.001 {
			t.Errorf("[%d] calculateMedian(%v) = %f; want %f", i, test.input, got, test.expected)
		}
	}
}
