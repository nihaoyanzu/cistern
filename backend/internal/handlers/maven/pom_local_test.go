package maven

import (
	"strings"
	"testing"
)

// ParsePomDependencies 是「粘贴 pom.xml 预热」的本地入口，不依赖网络。
func TestParsePomDependenciesLocalOnly(t *testing.T) {
	pom := `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId>
  <artifactId>demo</artifactId>
  <version>1.0.0</version>
  <properties><spring.version>6.1.0</spring.version></properties>
  <dependencyManagement>
    <dependencies>
      <dependency>
        <groupId>org.springframework</groupId>
        <artifactId>spring-core</artifactId>
        <version>${spring.version}</version>
      </dependency>
    </dependencies>
  </dependencyManagement>
  <dependencies>
    <dependency>
      <groupId>com.google.guava</groupId>
      <artifactId>guava</artifactId>
      <version>33.0.0-jre</version>
    </dependency>
    <dependency>
      <groupId>junit</groupId>
      <artifactId>junit</artifactId>
      <version>4.13.2</version>
      <scope>test</scope>
    </dependency>
    <dependency>
      <groupId>no.version</groupId>
      <artifactId>managed-elsewhere</artifactId>
    </dependency>
  </dependencies>
</project>`

	coords, skipped := ParsePomDependencies(pom)
	got := map[string]bool{}
	for _, c := range coords {
		got[c.String()] = true
	}
	for _, want := range []string{
		"com.google.guava:guava:33.0.0-jre",
	} {
		if !got[want] {
			t.Errorf("missing %q in %v", want, coords)
		}
	}
	// 有直接依赖时 dependencyManagement 只用于补版本，不作为制品入队。
	if got["org.springframework:spring-core:6.1.0"] {
		t.Errorf("dependencyManagement entry should not be queued: %v", coords)
	}
	joined := strings.Join(skipped, "|")
	for _, want := range []string{"junit:junit:4.13.2 (test)", "managed-elsewhere"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing skipped %q in %v", want, skipped)
		}
	}
}

func TestParsePomDependenciesEmpty(t *testing.T) {
	if coords, skipped := ParsePomDependencies(""); coords != nil || skipped != nil {
		t.Fatalf("empty pom = %v / %v", coords, skipped)
	}
	if coords, skipped := ParsePomDependencies("<project>bad & xml</project>"); coords != nil && skipped == nil {
		t.Fatalf("broken xml = %v / %v", coords, skipped)
	}
}
