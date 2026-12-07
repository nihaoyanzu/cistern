package huggingface

import "testing"

func TestRepoFileSelector(t *testing.T) {
	for _, tc := range []struct {
		input, selector string
		want            bool
	}{
		{"unsloth/Qwen4-35B-A3B-GGUF:UD-Q4_K_M", "UD-Q4_K_M", true},
		{"unsloth/Qwen4-35B-A3B-GGUF@main:UD-Q4_K_M/file.gguf", "UD-Q4_K_M/file.gguf", true},
		{"https://hf-mirror.com/unsloth/Qwen4-35B-A3B-GGUF:UD-Q4_K_M", "UD-Q4_K_M", true},
		{"unsloth/Qwen4-35B-A3B-GGUF:../other", "", false},
		{"unsloth/Qwen4-35B-A3B-GGUF:", "", false},
	} {
		_, got, ok := SplitRepoFileSelector(tc.input)
		if ok != tc.want || (ok && got != tc.selector) {
			t.Errorf("%q: selector=%q ok=%v", tc.input, got, ok)
		}
	}
	if !MatchesFileSelector("UD-Q4_K_M/model-00001.gguf", "UD-Q4_K_M") {
		t.Fatal("directory selector did not include shard")
	}
	if MatchesFileSelector("UD-Q5/model.gguf", "UD-Q4_K_M") {
		t.Fatal("directory selector included another quantization")
	}
}
