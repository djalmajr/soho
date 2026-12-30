package shard

import (
	"fmt"
	"testing"
)

func TestAlpha(t *testing.T) {}

func TestBeta(t *testing.T) {}

func TestDelta(t *testing.T) {}

func TestGamma(t *testing.T) {}

func BenchmarkValue(b *testing.B) {
	for range b.N {
		Value()
	}
}

func FuzzValue(f *testing.F) {
	f.Add(1)
	f.Fuzz(func(t *testing.T, n int) {})
}

func ExampleValue() {
	// Output: 1
	fmt.Println(Value())
}
