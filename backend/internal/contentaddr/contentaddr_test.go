package contentaddr

import "testing"

func TestDigest(t *testing.T) {
	const sum = "75cb04902034d2bb61508b726a76fe1f31d38852450c694de624cc31d5d3"
	cases := []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{"aliyun absolute",
			"http://mirrors.aliyun.com/pypi/packages/ca/85/" + sum + "/pkg-4.8.0-cp310-cp310-manylinux_2_28_x86_64.whl",
			"blake2b:ca85" + sum, true},
		{"proxy path only",
			"/packages/3f/dd/3766b5f4d32e8a9b97d195496b0b01fbbe2e1a41669dab0cd6492a6ce199/ninja-1.13.2-py3-none-win_amd64.whl",
			"blake2b:3fdd3766b5f4d32e8a9b97d195496b0b01fbbe2e1a41669dab0cd6492a6ce199", true},
		{"official files host",
			"https://files.pythonhosted.org/packages/6e/53/ebfed7b689c338dd8ebeec9c0730c8d56821292f14e2536e5f3ef1a05744/ninja-1.13.2-py3-none-manylinux2014_x86_64.whl",
			"blake2b:6e53ebfed7b689c338dd8ebeec9c0730c8d56821292f14e2536e5f3ef1a05744", true},
		{"uppercase hex normalised",
			"/packages/3F/DD/3766B5F4D32E8A9B97D195496B0B01FBBE2E1A41669DAB0CD6492A6CE199/ninja.whl",
			"blake2b:3fdd3766b5f4d32e8a9b97d195496b0b01fbbe2e1a41669dab0cd6492a6ce199", true},
		{"metadata sibling", "/packages/6e/53/ebfed7b689c338dd8ebeec9c0730c8d56821292f14e2536e5f3ef1a05744/ninja.whl.metadata", "", false},
		{"legacy layout", "/packages/ninja/1.13.2/ninja-1.13.2-py3-none-win_amd64.whl", "", false},
		{"short segments", "/packages/3f/dd/abcd/ninja.whl", "", false},
		{"non hex", "/packages/zz/yy/" + sum + "/ninja.whl", "", false},
		{"empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Digest(tc.raw)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if got != tc.want {
				t.Fatalf("digest = %q, want %q", got, tc.want)
			}
		})
	}
}
