package maven

import (
	"strings"
	"testing"
)

func TestStripPrefixes(t *testing.T) {
	cases := map[string]string{
		"/maven2/org/x/y/1/y-1.jar":             "/org/x/y/1/y-1.jar",
		"/maven2":                               "/",
		"/maven2/":                              "/",
		"/org/x/y/1/y-1.jar":                    "/org/x/y/1/y-1.jar",
		"/repository/central/org/x/y/1/y-1.jar": "/org/x/y/1/y-1.jar",
		"/repository/central":                   "/",
	}
	for in, want := range cases {
		if got := StripMaven2Prefix(in); got != want && strings.HasPrefix(in, "/maven2") {
			t.Errorf("StripMaven2Prefix(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range cases {
		if got := StripRepoLayoutPrefix(in); got != want {
			t.Errorf("StripRepoLayoutPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLayoutIdentity(t *testing.T) {
	cases := []struct {
		path, group, artifact, version string
		isMeta, ok                     bool
	}{
		{
			"/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar",
			"org.apache.commons", "commons-lang3", "3.12.0", false, true,
		},
		{
			"/maven2/org/apache/commons/commons-lang3/maven-metadata.xml",
			"org.apache.commons", "commons-lang3", "", true, true,
		},
		{
			"/repository/central/com/google/guava/guava/33.0.0-jre/guava-33.0.0-jre.pom",
			"com.google.guava", "guava", "33.0.0-jre", false, true,
		},
		{
			"/org/apache/commons/commons-lang3/maven-metadata.xml.sha1",
			"org.apache.commons", "commons-lang3", "", true, true,
		},
		{"/org/x/y.jar", "", "", "", false, false},        // 段数不足
		{"/maven-metadata.xml", "", "", "", false, false}, // 无 group/artifact
		{"/org/x/1", "", "", "", false, false},            // 制品段数不足
	}
	for _, c := range cases {
		g, a, v, meta, ok := LayoutIdentity(c.path)
		if ok != c.ok || g != c.group || a != c.artifact || v != c.version || meta != c.isMeta {
			t.Errorf("LayoutIdentity(%q) = %q %q %q meta=%v ok=%v, want %q %q %q meta=%v ok=%v",
				c.path, g, a, v, meta, ok, c.group, c.artifact, c.version, c.isMeta, c.ok)
		}
	}
}

func TestPathClassification(t *testing.T) {
	pkg := "/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar"
	if !IsMavenPath(pkg) || !IsPackagePath(pkg) || IsMetadataPath(pkg) {
		t.Fatal("package path misclassified")
	}
	meta := "/org/apache/commons/commons-lang3/maven-metadata.xml"
	if !IsMavenPath(meta) || !IsMetadataPath(meta) || IsPackagePath(meta) {
		t.Fatal("metadata path misclassified")
	}
	// 文件名必须以 artifactId- 开头，避免把任意 HTML 当制品
	for _, p := range []string{
		"/org/x/y/1/other-1.jar",
		"/org/x/y/1/y-1.html",
		"/org/x/y/1",
		"/react",
		"/simple/pip/",
	} {
		if IsPackagePath(p) {
			t.Errorf("IsPackagePath(%q) = true", p)
		}
	}
	// classifier / 时间戳 SNAPSHOT / checksum
	for _, p := range []string{
		"/org/x/y/1/y-1-sources.jar",
		"/org/x/y/1.0-SNAPSHOT/y-1.0-20240101.120000-1.jar",
		"/org/x/y/1/y-1.jar.sha1",
		"/org/x/y/1/y-1.pom.md5",
		"/org/x/y/1/y-1.aar",
		"/org/x/y/1/y-1.module",
	} {
		if !IsPackagePath(p) {
			t.Errorf("IsPackagePath(%q) = false", p)
		}
	}
	if !IsMavenArtifactURL("https://repo1.maven.org/maven2/org/x/y/1/y-1.jar") {
		t.Fatal("artifact URL not recognised")
	}
	if IsMavenArtifactURL("https://example.com/foo") {
		t.Fatal("unrelated URL accepted")
	}
}

func TestNormalizePackaging(t *testing.T) {
	cases := []struct {
		packaging, classifier string
		ext, cls              string
	}{
		{"", "", "jar", ""},
		{"jar", "", "jar", ""},
		{"bundle", "", "jar", ""},
		{"maven-plugin", "", "jar", ""},
		{"ejb", "", "jar", ""},
		{"pom", "", "pom", ""},
		{"test-jar", "", "jar", "tests"},
		{"test-jar", "custom", "jar", "custom"},
		{"ejb-client", "", "jar", "client"},
		{"java-source", "", "jar", "sources"},
		{"javadoc", "", "jar", "javadoc"},
		{"war", "", "war", ""},
		{"tar.gz", "", "tar.gz", ""},
		{"JAR", "", "jar", ""},
		{" jar ", "", "jar", ""},
	}
	for _, c := range cases {
		ext, cls := NormalizePackaging(c.packaging, c.classifier)
		if ext != c.ext || cls != c.cls {
			t.Errorf("NormalizePackaging(%q, %q) = %q/%q, want %q/%q", c.packaging, c.classifier, ext, cls, c.ext, c.cls)
		}
	}
}

func TestCoordAndArtifactURL(t *testing.T) {
	if got := CoordPath("org.apache.commons", "commons-lang3", "3.12.0"); got != "/org/apache/commons/commons-lang3/3.12.0" {
		t.Fatalf("CoordPath = %q", got)
	}
	got := ArtifactURL("https://repo1.maven.org/maven2/", "org.apache.commons", "commons-lang3", "3.12.0", "jar")
	if got != "https://repo1.maven.org/maven2/org/apache/commons/commons-lang3/3.12.0/commons-lang3-3.12.0.jar" {
		t.Fatalf("ArtifactURL = %q", got)
	}
	got = ArtifactURLWithClassifier("https://repo1.maven.org/maven2", "org.x", "y", "1", "test-jar", "")
	if got != "https://repo1.maven.org/maven2/org/x/y/1/y-1-tests.jar" {
		t.Fatalf("ArtifactURLWithClassifier = %q", got)
	}
	got = ArtifactURLWithClassifier("https://repo1.maven.org/maven2", "org.x", "y", "1", "jar", "linux-x86_64")
	if got != "https://repo1.maven.org/maven2/org/x/y/1/y-1-linux-x86_64.jar" {
		t.Fatalf("classifier URL = %q", got)
	}
	// 空上游不能拼出相对 URL
	if got := ArtifactURL("", "g", "a", "1", "jar"); got != "" {
		t.Fatalf("empty upstream = %q", got)
	}
}

func TestSkipPrefetch(t *testing.T) {
	for _, p := range []string{"test-jar", "java-source", "javadoc", " TEST-JAR "} {
		if !SkipPrefetchPackaging(p) {
			t.Errorf("SkipPrefetchPackaging(%q) = false", p)
		}
	}
	for _, p := range []string{"jar", "pom", "war", ""} {
		if SkipPrefetchPackaging(p) {
			t.Errorf("SkipPrefetchPackaging(%q) = true", p)
		}
	}
	for _, c := range []string{"tests", "test", "sources", "javadoc", " SOURCES "} {
		if !SkipPrefetchClassifier(c) {
			t.Errorf("SkipPrefetchClassifier(%q) = false", c)
		}
	}
	for _, c := range []string{"linux-x86_64", "natives", ""} {
		if SkipPrefetchClassifier(c) {
			t.Errorf("SkipPrefetchClassifier(%q) = true", c)
		}
	}
}

func TestDetectContentType(t *testing.T) {
	cases := []struct {
		path, upCT, want string
	}{
		{"/org/x/y/maven-metadata.xml", "text/plain", "application/xml"},
		{"/org/x/y/1/y-1.pom", "", "application/xml"},
		{"/org/x/y/1/y-1.module", "", "application/xml"},
		{"/org/x/y/1/y-1.jar", "application/octet-stream", "application/java-archive"},
		{"/org/x/y/1/y-1.war", "", "application/java-archive"},
		{"/org/x/y/1/y-1.aar", "", "application/java-archive"},
		{"/org/x/y/1/y-1.zip", "", "application/java-archive"},
	}
	for _, c := range cases {
		if got := DetectContentType(c.path, c.upCT, nil); got != c.want {
			t.Errorf("DetectContentType(%q, %q) = %q, want %q", c.path, c.upCT, got, c.want)
		}
	}
}

func TestIndexETag(t *testing.T) {
	if IndexETag([]byte("a")) != IndexETag([]byte("a")) {
		t.Fatal("etag not stable")
	}
	if IndexETag([]byte("a")) == IndexETag([]byte("b")) {
		t.Fatal("etag collision")
	}
}
