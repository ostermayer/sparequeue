package main

import (
	"testing"

	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestBetterDefault(t *testing.T) {
	small, large := worker.Model{SizeBytes: 1}, worker.Model{SizeBytes: 9}
	slow := worker.Model{SizeBytes: 99, Slow: true}
	if !betterDefault(large, small) || betterDefault(small, large) || betterDefault(slow, small) || !betterDefault(small, slow) {
		t.Error("the default is not the largest fast model")
	}
}
