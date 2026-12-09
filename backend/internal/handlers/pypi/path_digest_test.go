package pypi

import "testing"

func TestPathContentDigest(t *testing.T) {
	const sum = "75cb04902034d2bb61508b726a76fe1f31d38852450c694de624cc31d5d3"
	cases := []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{
			name: "aliyun absolute",
			raw:  "http://mirrors.aliyun.com/pypi/packages/ca/85/" + sum + "/nvidia_cutlass_dsl_libs_base-4.8.0-cp310-cp310-manylinux_2_28_x86_64.whl",
			want: "blake2b:ca85" + sum,
			ok:   true,
		},
		{
			name: "proxy path only",
			raw:  "/packages/3f/dd/3766b5f4d32e8a9b97d195496b0b01fbbe2e1a41669dab0cd6492a6ce199/ninja-1.13.2-py3-none-win_amd64.whl",
			want: "blake2b:3fdd3766b5f4d32e8a9b97d195496b0b01fbbe2e1a41669dab0cd6492a6ce199",
			ok:   true,
		},
		{
			name: "official files host",
			raw:  "https://files.pythonhosted.org/packages/6e/53/ebfed7b689c338dd8ebeec9c0730c8d56821292f14e2536e5f3ef1a05744/ninja-1.13.2-py3-none-manylinux2014_x86_64.manylinux_2_17_x86_64.whl",
			want: "blake2b:6e53ebfed7b689c338dd8ebeec9c0730c8d56821292f14e2536e5f3ef1a05744",
			ok:   true,
		},
		{
			name: "metadata sibling is not the file content",
			raw:  "/packages/6e/53/ebfed7b689c338dd8ebeec9c0730c8d56821292f14e2536e5f3ef1a05744/ninja-1.13.2-py3-none-manylinux2014_x86_64.whl.metadata",
			ok:   false,
		},
		{
			name: "legacy layout without content hash",
			raw:  "/packages/ninja/1.13.2/ninja-1.13.2-py3-none-win_amd64.whl",
			ok:   false,
		},
		{
			name: "short hash segments",
			raw:  "/packages/3f/dd/abcd/ninja-1.13.2-py3-none-win_amd64.whl",
			ok:   false,
		},
		{
			name: "non hex hash",
			raw:  "/packages/zz/yy/" + sum + "/ninja-1.13.2-py3-none-win_amd64.whl",
			ok:   false,
		},
		{name: "empty", raw: "", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := PathContentDigest(tc.raw)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if got != tc.want {
				t.Fatalf("digest = %q, want %q", got, tc.want)
			}
		})
	}
}
