package api

import "testing"

func TestPyPISimpleRoot(t *testing.T) {
	cases := map[string]string{
		"":                         "",
		"https://pypi.org":         "https://pypi.org/simple/",
		"https://pypi.org/":        "https://pypi.org/simple/",
		"https://pypi.org/simple":  "https://pypi.org/simple/",
		"https://pypi.org/simple/": "https://pypi.org/simple/",
		"https://pypi.tuna.tsinghua.edu.cn/simple":      "https://pypi.tuna.tsinghua.edu.cn/simple/",
		"https://mirror.example.com/pypi":               "https://mirror.example.com/pypi/simple/",
		"https://mirror.example.com/PyPI/SIMPLE":        "https://mirror.example.com/PyPI/SIMPLE/",
		"  https://mirror.example.com/simple  ":         "https://mirror.example.com/simple/",
		"https://mirror.example.com/simple-extra":       "https://mirror.example.com/simple-extra/simple/",
		"https://user:pw@mirror.example.com/simple":     "https://user:pw@mirror.example.com/simple/",
		"https://mirror.example.com/nested/simple/path": "https://mirror.example.com/nested/simple/path/simple/",
	}
	for in, want := range cases {
		if got := pypiSimpleRoot(in); got != want {
			t.Fatalf("pypiSimpleRoot(%q) = %q, want %q", in, got, want)
		}
	}
}
