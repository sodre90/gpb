package recognition

import "math"

// quantized scales a vector to the whole range of a signed byte before rounding it: cosine takes no
// notice of length, and the finer steps lose less. Measured 2026-12-24, 768 numbers as bytes find as
// well as 32-bit floats (80.8 % both, first five of 3600). A vector with no direction is nil.
func quantized(values []float64) []int8 {
	largest := 0.0
	for _, value := range values {
		largest = math.Max(largest, math.Abs(value))
	}
	if largest == 0 {
		return nil
	}
	vector := make([]int8, len(values))
	for i, value := range values {
		vector[i] = int8(math.Round(value / largest * math.MaxInt8))
	}
	return vector
}

// dot takes eight at a time, which is most of what a search of a hundred thousand vectors costs.
func dot(a, b []int8) int32 {
	b = b[:len(a)]
	var sum int32
	for len(a) >= 8 && len(b) >= 8 {
		x, y := a[:8:8], b[:8:8]
		sum += int32(x[0])*int32(y[0]) + int32(x[1])*int32(y[1]) + int32(x[2])*int32(y[2]) + int32(x[3])*int32(y[3]) +
			int32(x[4])*int32(y[4]) + int32(x[5])*int32(y[5]) + int32(x[6])*int32(y[6]) + int32(x[7])*int32(y[7])
		a, b = a[8:], b[8:]
	}
	for i := range a {
		sum += int32(a[i]) * int32(b[i])
	}
	return sum
}

func length(vector []int8) float32 { return float32(math.Sqrt(float64(dot(vector, vector)))) }

func asBytes(vector []int8) []byte {
	stored := make([]byte, len(vector))
	for i, value := range vector {
		stored[i] = byte(value)
	}
	return stored
}

func fromBytes(stored []byte) []int8 {
	vector := make([]int8, len(stored))
	for i, value := range stored {
		vector[i] = int8(value)
	}
	return vector
}

// floatDot keeps eight sums going, so that no addition waits for the one before it: comparing
// thousands of people with each other is nearly all this.
func floatDot(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3, s4, s5, s6, s7 float32
	for len(a) >= 8 && len(b) >= 8 {
		x, y := a[:8:8], b[:8:8]
		s0, s1, s2, s3 = s0+x[0]*y[0], s1+x[1]*y[1], s2+x[2]*y[2], s3+x[3]*y[3]
		s4, s5, s6, s7 = s4+x[4]*y[4], s5+x[5]*y[5], s6+x[6]*y[6], s7+x[7]*y[7]
		a, b = a[8:], b[8:]
	}
	for i := range a {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3 + s4 + s5 + s6 + s7
}

func unitLength(vector []float32) float32 {
	return float32(math.Sqrt(float64(floatDot(vector, vector))))
}
