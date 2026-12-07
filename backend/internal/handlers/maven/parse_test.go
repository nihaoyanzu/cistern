package maven

import (
	"errors"
	"strings"
	"testing"
)

func TestCoordinateString(t *testing.T) {
	cases := []struct {
		in   Coordinate
		want string
	}{
		{Coordinate{"g", "a", "1", "", "", ""}, "g:a:1"},
		{Coordinate{"g", "a", "1", "", "jar", ""}, "g:a:1"},
		{Coordinate{"g", "a", "1", "", "POM", ""}, "g:a:1@pom"},
		{Coordinate{"g", "a", "1", "", "", "sources"}, "g:a:1@jar:sources"},
		{Coordinate{"g", "a", "1", "", "test-jar", "tests"}, "g:a:1@test-jar:tests"},
	}
	for _, c := range cases {
		if got := c.in.String(); got != c.want {
			t.Errorf("String(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestParseCoordinate(t *testing.T) {
	ok := []struct {
		raw  string
		want Coordinate
	}{
		{"org.x:y:1.0", Coordinate{"org.x", "y", "1.0", "", "jar", ""}},
		{`"org.x:y:1.0"`, Coordinate{"org.x", "y", "1.0", "", "jar", ""}},
		{"'org.x:y:1.0-SNAPSHOT'", Coordinate{"org.x", "y", "1.0-SNAPSHOT", "", "jar", ""}},
		{"org.x:y:1.0@pom", Coordinate{"org.x", "y", "1.0", "", "pom", ""}},
		{"org.x:y:1.0@test-jar", Coordinate{"org.x", "y", "1.0", "", "test-jar", ""}},
		{"org.x:y:1.0@jar:sources", Coordinate{"org.x", "y", "1.0", "", "jar", "sources"}},
		{"org.x:y:1.0@JAR:Test-Jar", Coordinate{"org.x", "y", "1.0", "", "jar", "test-jar"}},
		{"org.x:y:1.0 extra-noise", Coordinate{"org.x", "y", "1.0", "", "jar", ""}},
		{"  org.x:y:1.0  ", Coordinate{"org.x", "y", "1.0", "", "jar", ""}},
	}
	for _, c := range ok {
		got, found := ParseCoordinate(c.raw)
		if !found {
			t.Errorf("ParseCoordinate(%q) not found", c.raw)
			continue
		}
		if got != c.want {
			t.Errorf("ParseCoordinate(%q) = %+v, want %+v", c.raw, got, c.want)
		}
	}
	for _, raw := range []string{
		"", "   ", "# comment", "// comment", "http://x/y.jar", "https://x/y.jar",
		"not-a-coordinate", "g:a",
	} {
		if got, found := ParseCoordinate(raw); found {
			t.Errorf("ParseCoordinate(%q) = %+v, want not found", raw, got)
		}
	}
	// 空包装后缀按默认 jar 处理
	for _, raw := range []string{"g:a:v@", "g:a:v@jar:"} {
		got, found := ParseCoordinate(raw)
		if !found || got.Packaging != "jar" || got.Classifier != "" {
			t.Errorf("ParseCoordinate(%q) = %+v %v", raw, got, found)
		}
	}
}

func TestParseGAVList(t *testing.T) {
	text := strings.Join([]string{
		"# comment",
		"org.x:y:1.0",
		"org.x:y:1.0",
		"org.x:z:2.0@pom",
		"bad line",
		"  ",
		"// another comment",
	}, "\n")
	coords, skipped := ParseGAVList(text)
	if len(coords) != 2 {
		t.Fatalf("coords = %+v", coords)
	}
	if coords[0].String() != "org.x:y:1.0" || coords[1].String() != "org.x:z:2.0@pom" {
		t.Fatalf("coords = %+v", coords)
	}
	if len(skipped) != 1 || skipped[0] != "bad line" {
		t.Fatalf("skipped = %v", skipped)
	}
}

func TestLookLikePom(t *testing.T) {
	for _, text := range []string{
		`<project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>a</artifactId></project>`,
		`<project><modelVersion>4.0.0</modelVersion><dependencies><dependency></dependency></dependencies></project>`,
		`<project xmlns="http://maven.apache.org/POM/4.0.0"><artifactId>x</artifactId></project>`,
	} {
		if !LookLikePom(text) {
			t.Errorf("LookLikePom(%q) = false", text)
		}
	}
	for _, text := range []string{"", "   ", "<html>hello</html>", "org.x:y:1.0"} {
		if LookLikePom(text) {
			t.Errorf("LookLikePom(%q) = true", text)
		}
	}
}

func TestLookLikeGAVList(t *testing.T) {
	if !LookLikeGAVList("org.x:y:1.0\norg.x:z:2.0\n# c") {
		t.Fatal("gav list not recognised")
	}
	if LookLikeGAVList("not-a-coord\nanother\nline") {
		t.Fatal("garbage accepted")
	}
	if LookLikeGAVList("<project><artifactId>x</artifactId></project>") {
		t.Fatal("pom accepted as gav list")
	}
	if LookLikeGAVList("aVersion=1.0.0") {
		t.Fatal("properties accepted as gav list")
	}
}

func TestSplitPropertiesKV(t *testing.T) {
	cases := []struct {
		line, key, val string
		ok             bool
	}{
		{"foo=org.x:y:1.0", "foo", "org.x:y:1.0", true},
		{"foo = org.x:y:1.0 # note", "foo", "org.x:y:1.0", true},
		{`foo="1.0.0"`, "foo", "1.0.0", true},
		{`foo='a#b'`, "foo", "a#b", true},
		{`foo="a#b" # comment`, "foo", "a#b", true},
		{"foo=   ", "", "", false},
		{"=x", "", "", false},
		{"novalue", "", "", false},
		{"# comment=x", "", "", false},
	}
	for _, c := range cases {
		key, val, ok := splitPropertiesKV(c.line)
		if ok != c.ok || key != c.key || val != c.val {
			t.Errorf("splitPropertiesKV(%q) = %q %q %v, want %q %q %v", c.line, key, val, ok, c.key, c.val, c.ok)
		}
	}
}

func TestLooksLikeVersionToken(t *testing.T) {
	for _, v := range []string{"3.27.7", "0.0.48", "7.1.0-SNAPSHOT", "1.2"} {
		if !looksLikeVersionToken(v) {
			t.Errorf("looksLikeVersionToken(%q) = false", v)
		}
	}
	for _, v := range []string{"", "true", "false", "abc", "1.2$", "snapshot"} {
		if looksLikeVersionToken(v) {
			t.Errorf("looksLikeVersionToken(%q) = true", v)
		}
	}
}

func TestLookLikeGradleProperties(t *testing.T) {
	for _, text := range []string{
		"dep=org.x:y:1.0\nother=org.x:z:2.0",
		"springVersion=3.2.1\nkotlinVersion=1.9.22\njacksonVersion=2.15.0",
	} {
		if !LookLikeGradleProperties(text) {
			t.Errorf("LookLikeGradleProperties(%q) = false", text)
		}
	}
	for _, text := range []string{
		"",
		"springVersion=3.2.1",
		"no equals sign here",
		"<project><artifactId>x</artifactId></project>",
		"plugins { id 'java' }\ndependencies { implementation 'g:a:1' }",
	} {
		if LookLikeGradleProperties(text) {
			t.Errorf("LookLikeGradleProperties(%q) = true", text)
		}
	}
}

func TestParseGradleProperties(t *testing.T) {
	text := strings.Join([]string{
		"# comment",
		"dep1=org.x:y:1.0",
		"dep2 = org.x:z:2.0",
		"dep3=org.x:y:1.0",
		"springVersion=3.2.1",
		"novalue",
	}, "\n")
	coords, skipped := ParseGradleProperties(text)
	if len(coords) != 2 {
		t.Fatalf("coords = %+v", coords)
	}
	if len(skipped) != 2 || skipped[0] != "springVersion=3.2.1" || skipped[1] != "novalue" {
		t.Fatalf("skipped = %v", skipped)
	}

	coords, skipped = ParseGradleProperties("springVersion=3.2.1\nkotlinVersion=1.9.22")
	if len(coords) != 0 || len(skipped) != 3 {
		t.Fatalf("version-only: coords=%v skipped=%v", coords, skipped)
	}
	if !strings.Contains(skipped[0], "无法预取") {
		t.Fatalf("missing guidance: %v", skipped)
	}
}

func TestBuildGradle(t *testing.T) {
	text := strings.Join([]string{
		"plugins { id 'java' }",
		"dependencies {",
		`    implementation 'org.slf4j:slf4j-api:2.0.9'`,
		`    api("org.x:y:1.0")`,
		`    testImplementation 'junit:junit:4.13.2'`,
		`    implementation group: 'com.google.guava', name: 'guava', version: '33.0.0-jre'`,
		`    testCompile group: 'org.test', name: 't', version: '1.0'`,
		"}",
	}, "\n")
	if !LookLikeBuildGradle(text) {
		t.Fatal("build.gradle not recognised")
	}
	coords, skipped := ParseBuildGradle(text)
	want := map[string]bool{
		"org.slf4j:slf4j-api:2.0.9":         true,
		"org.x:y:1.0":                       true,
		"com.google.guava:guava:33.0.0-jre": true,
	}
	if len(coords) != len(want) {
		t.Fatalf("coords = %+v", coords)
	}
	for _, c := range coords {
		if !want[c.String()] {
			t.Errorf("unexpected coordinate %s", c.String())
		}
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %v", skipped)
	}
	for _, s := range skipped {
		if !strings.HasSuffix(s, "(test)") {
			t.Errorf("skipped entry not marked test: %q", s)
		}
	}

	if LookLikeBuildGradle("<project><artifactId>x</artifactId></project>") {
		t.Fatal("pom accepted as build.gradle")
	}
	if LookLikeBuildGradle("name = 'x'") {
		t.Fatal("unrelated text accepted")
	}
}

func TestLibsVersionsTOML(t *testing.T) {
	text := strings.Join([]string{
		"[versions]",
		`guava = "33.0.0-jre"`,
		`kotlin = "1.9.22"`,
		"",
		"[libraries]",
		`guava = { module = "com.google.guava:guava", version.ref = "guava" }`,
		`kotlin = { group = "org.jetbrains.kotlin", name = "kotlin-stdlib", version = "1.9.22" }`,
		`short = "org.x:y:2.0"`,
		`bad = { module = "g:a" }`,
	}, "\n")
	if !LookLikeLibsVersionsTOML(text) {
		t.Fatal("libs.versions.toml not recognised")
	}
	if !LookLikeLibsVersionsTOML("[versions]\nfoo = \"1\"\nmodule = \"g:a\"") {
		t.Fatal("versions+module not recognised")
	}
	if LookLikeLibsVersionsTOML("plain text") {
		t.Fatal("plain text accepted")
	}
	if LookLikeLibsVersionsTOML("<project><artifactId>x</artifactId></project>") {
		t.Fatal("pom accepted")
	}

	coords, skipped := ParseLibsVersionsTOML(text)
	want := map[string]bool{
		"com.google.guava:guava:33.0.0-jre":         true,
		"org.jetbrains.kotlin:kotlin-stdlib:1.9.22": true,
		"org.x:y:2.0": true,
	}
	if len(coords) != len(want) {
		t.Fatalf("coords = %+v", coords)
	}
	for _, c := range coords {
		if !want[c.String()] {
			t.Errorf("unexpected coordinate %s", c.String())
		}
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "bad") {
		t.Fatalf("skipped = %v", skipped)
	}
}

const samplePom = `<project xmlns="http://maven.apache.org/POM/4.0.0" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:schemaLocation="http://maven.apache.org/POM/4.0.0 https://maven.apache.org/xsd/maven-4.0.0.xsd">
  <modelVersion>4.0.0</modelVersion>
  <parent>
    <groupId>com.example</groupId>
    <artifactId>parent</artifactId>
    <version>1.0.0</version>
  </parent>
  <artifactId>demo</artifactId>
  <packaging>pom</packaging>
  <properties>
    <slf4j.version>2.0.9</slf4j.version>
  </properties>
  <dependencyManagement>
    <dependencies>
      <dependency>
        <groupId>org.slf4j</groupId>
        <artifactId>slf4j-api</artifactId>
        <version>${slf4j.version}</version>
      </dependency>
      <dependency>
        <groupId>com.example</groupId>
        <artifactId>bom</artifactId>
        <version>1.0.0</version>
        <type>pom</type>
        <scope>import</scope>
      </dependency>
      <dependency>
        <groupId>bad-no-version</groupId>
        <artifactId>x</artifactId>
      </dependency>
    </dependencies>
  </dependencyManagement>
  <dependencies>
    <dependency>
      <groupId>org.slf4j</groupId>
      <artifactId>slf4j-api</artifactId>
    </dependency>
    <dependency>
      <groupId>junit</groupId>
      <artifactId>junit</artifactId>
      <version>4.13.2</version>
      <scope>test</scope>
    </dependency>
    <dependency>
      <groupId>org.x</groupId>
      <artifactId>native</artifactId>
      <version>1.0</version>
      <classifier>sources</classifier>
    </dependency>
    <dependency>
      <groupId>org.opt</groupId>
      <artifactId>opt</artifactId>
      <version>1.0</version>
      <optional>true</optional>
    </dependency>
    <dependency>
      <groupId>org.bad</groupId>
      <artifactId>bad</artifactId>
    </dependency>
  </dependencies>
</project>`

const sampleParentPom = `<project>
  <groupId>com.example</groupId>
  <artifactId>parent</artifactId>
  <version>1.0.0</version>
  <properties>
    <dep.version>1.2.3</dep.version>
  </properties>
  <dependencyManagement>
    <dependencies>
      <dependency>
        <groupId>com.example</groupId>
        <artifactId>dep</artifactId>
        <version>${dep.version}</version>
      </dependency>
    </dependencies>
  </dependencyManagement>
</project>`

const sampleBomPom = `<project>
  <groupId>com.example</groupId>
  <artifactId>bom</artifactId>
  <version>1.0.0</version>
  <dependencyManagement>
    <dependencies>
      <dependency>
        <groupId>com.example</groupId>
        <artifactId>bomdep</artifactId>
        <version>3.0.0</version>
      </dependency>
    </dependencies>
  </dependencyManagement>
</project>`

func TestResolvePomDependenciesWithFetch(t *testing.T) {
	var fetched []string
	fetch := func(g, a, v string) ([]byte, error) {
		fetched = append(fetched, g+":"+a+":"+v)
		switch a {
		case "parent":
			return []byte(sampleParentPom), nil
		case "bom":
			return []byte(sampleBomPom), nil
		default:
			return nil, errors.New("not found")
		}
	}
	coords, skipped := ResolvePomDependencies(samplePom, fetch)
	got := map[string]bool{}
	for _, c := range coords {
		got[c.String()] = true
	}
	want := []string{
		"org.slf4j:slf4j-api:2.0.9",
		"com.example:dep:1.2.3",
		"com.example:bomdep:3.0.0",
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing coordinate %s in %+v", w, got)
		}
	}
	if len(coords) != len(want) {
		t.Errorf("coords = %+v", coords)
	}
	if len(fetched) != 2 || fetched[0] != "com.example:parent:1.0.0" || fetched[1] != "com.example:bom:1.0.0" {
		t.Errorf("fetched = %v", fetched)
	}
	joined := strings.Join(skipped, "|")
	for _, wantSkip := range []string{"junit:junit:4.13.2 (test)", "org.x:native:1.0 (classifier:sources)", "org.opt:opt:1.0 (optional)", "org.bad:bad:"} {
		if !strings.Contains(joined, wantSkip) {
			t.Errorf("missing skipped %q in %v", wantSkip, skipped)
		}
	}
}

func TestResolvePomDependenciesWithoutFetch(t *testing.T) {
	coords, skipped := ResolvePomDependencies(samplePom, nil)
	got := map[string]bool{}
	for _, c := range coords {
		got[c.String()] = true
	}
	if !got["org.slf4j:slf4j-api:2.0.9"] {
		t.Errorf("missing slf4j in %+v", got)
	}
	if !got["com.example:bom:1.0.0@pom"] {
		t.Errorf("missing unexpanded bom in %+v", got)
	}
	joined := strings.Join(skipped, "|")
	if !strings.Contains(joined, "parent com.example:parent:1.0.0（需回源补版本）") {
		t.Errorf("missing parent hint: %v", skipped)
	}
}

func TestResolvePomDependenciesEmptyAndBroken(t *testing.T) {
	if coords, skipped := ResolvePomDependencies("", nil); coords != nil || skipped != nil {
		t.Fatalf("empty pom = %v %v", coords, skipped)
	}
	coords, skipped := ResolvePomDependencies("<project><artifactId>a</artifactId><description>bad & xml</description></project>", nil)
	if coords != nil || len(skipped) != 1 || !strings.Contains(skipped[0], "parse error") {
		t.Fatalf("broken pom = %v %v", coords, skipped)
	}
}

func TestResolvePomDependenciesFetchErrors(t *testing.T) {
	fetch := func(g, a, v string) ([]byte, error) {
		return nil, errors.New("boom")
	}
	_, skipped := ResolvePomDependencies(samplePom, fetch)
	joined := strings.Join(skipped, "|")
	if !strings.Contains(joined, "parent com.example:parent:1.0.0 拉取失败: boom") {
		t.Errorf("missing parent fetch error: %v", skipped)
	}
	if !strings.Contains(joined, "bom com.example:bom:1.0.0 拉取失败: boom") {
		t.Errorf("missing bom fetch error: %v", skipped)
	}
}

func TestResolvePomDependenciesParentParseFail(t *testing.T) {
	fetch := func(g, a, v string) ([]byte, error) {
		if a == "parent" {
			return []byte("<project><artifactId>broken</artifactId>"), nil
		}
		return nil, errors.New("no bom")
	}
	_, skipped := ResolvePomDependencies(samplePom, fetch)
	if !strings.Contains(strings.Join(skipped, "|"), "parent com.example:parent:1.0.0 解析失败") {
		t.Fatalf("missing parent parse error: %v", skipped)
	}
}

func TestParsePomDocumentFallback(t *testing.T) {
	text := `<project>
  <parent><groupId>g</groupId><artifactId>p</artifactId><version>1</version></parent>
  <artifactId>a</artifactId>
  <description>bad & xml</description>
  <dependencies>
    <dependency><groupId>org.x</groupId><artifactId>y</artifactId><version>1</version></dependency>
  </dependencies>
</project>`
	pom, err := parsePomDocument(text)
	if err != nil {
		t.Fatalf("parsePomDocument: %v", err)
	}
	if pom.ArtifactID != "a" || pom.Parent.GroupID != "g" || len(pom.Dependencies.Dependency) != 1 {
		t.Fatalf("pom = %+v", pom)
	}
	if pom.Dependencies.Dependency[0].ArtifactID != "y" {
		t.Fatalf("dependency = %+v", pom.Dependencies.Dependency[0])
	}
}

func TestResolvePropsAndFlatten(t *testing.T) {
	props := map[string]string{
		"java.version": "17",
		"compiler":     "${java.version}",
		"nested":       "${compiler}",
		"missing":      "${nope}",
	}
	out := flattenProps(props)
	if out["nested"] != "17" || out["compiler"] != "17" {
		t.Fatalf("flatten = %v", out)
	}
	if out["missing"] != "${nope}" {
		t.Fatalf("unresolved prop = %q", out["missing"])
	}
	if got := resolveProps("plain", props); got != "plain" {
		t.Fatalf("resolveProps plain = %q", got)
	}
	if got := resolveProps("${java.version}", nil); got != "${java.version}" {
		t.Fatalf("resolveProps nil = %q", got)
	}
}
