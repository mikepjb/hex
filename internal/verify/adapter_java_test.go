package verify

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestJavaFormatArgsCarryRangesAndEndWithPath(t *testing.T) {
	args := javaFormatArgs("/jars/gjf.jar", "src/A.java", []LineRange{
		{Start: 4, End: 4},
		{Start: 6, End: 8},
	})
	want := []string{
		"-jar", "/jars/gjf.jar",
		"--dry-run",
		"--set-exit-if-changed",
		"--lines=4:4",
		"--lines=6:8",
		"src/A.java",
	}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Fatalf("expected %v, got %v", want, args)
	}
	// google-java-format rejects "--", so the path must be last with no
	// separator, and no range may follow it.
	if args[len(args)-1] != "src/A.java" {
		t.Fatalf("the path must be the last argument: %v", args)
	}
}

func TestJavaFormatArgsWithoutRangesChecksWholeFile(t *testing.T) {
	args := javaFormatArgs("/jars/gjf.jar", "A.java", nil)
	for _, arg := range args {
		if strings.HasPrefix(arg, "--lines") {
			t.Fatalf("no range must mean the whole file: %v", args)
		}
	}
	if args[len(args)-1] != "A.java" {
		t.Fatalf("the path must be the last argument: %v", args)
	}
}

// The real tool, so two behaviours cannot drift: a dirty changed range is
// reported and a clean one is not, and misformatting outside the changed
// range stays out of the report.
func TestJavaFmtAdapterReportsOnlyDirtyChangedRange(t *testing.T) {
	jar := requireJavaFormatJar(t)
	dir := t.TempDir()
	// Line 4 is misformatted and line 7 is clean; the change touched 4..7.
	writeFileOrFail(t, filepath.Join(dir, "A.java"), strings.Join([]string{
		"package demo;",
		"",
		"public class A {",
		"  public int bad( int x ){ return x+1; }",
		"",
		"  public int ok(int y) {",
		"    return y + 2;",
		"  }",
		"}",
	}, "\n"))
	adapter := &JavaFmtAdapter{JarPath: jar}
	request := Request{WorkDir: dir, Ranges: map[string][]LineRange{
		"A.java": {{Start: 4, End: 4}, {Start: 6, End: 7}},
	}}
	diagnostics, err := adapter.Run(context.Background(), request)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(diagnostics) != 1 {
		t.Fatalf("expected only the dirty range, got %+v", diagnostics)
	}
	found := diagnostics[0]
	if found.Path != "A.java" || found.Rule != "java-format" ||
		found.LineStart != 4 || found.LineEnd != 4 {
		t.Fatalf("unexpected diagnostic: %+v", found)
	}
}

// A change that leaves a previously-dirty region untouched reports nothing:
// the formatter is never run over lines the change did not write.
func TestJavaFmtAdapterIgnoresMisformattingOutsideChange(t *testing.T) {
	jar := requireJavaFormatJar(t)
	dir := t.TempDir()
	writeFileOrFail(t, filepath.Join(dir, "A.java"), strings.Join([]string{
		"package demo;",
		"",
		"public class A {",
		"  public int bad( int x ){ return x+1; }",
		"",
		"  public int ok(int y) {",
		"    return y + 2;",
		"  }",
		"}",
	}, "\n"))
	adapter := &JavaFmtAdapter{JarPath: jar}
	diagnostics, err := adapter.Run(context.Background(), Request{
		WorkDir: dir,
		Ranges:  map[string][]LineRange{"A.java": {{Start: 6, End: 7}}},
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(diagnostics) != 0 {
		t.Fatalf("misformatting outside the change must be ignored, got %+v", diagnostics)
	}
}

func TestResolveJavaFormatJarPrefersProjectRoot(t *testing.T) {
	t.Setenv("JAVA_FMT_JAR", "")
	dir := t.TempDir()
	writeFileOrFail(t, filepath.Join(dir, "google-java-format.jar"), "jar")
	if got := ResolveJavaFormatJar(dir); got != filepath.Join(dir, "google-java-format.jar") {
		t.Fatalf("expected the project-root jar, got %q", got)
	}
	if got := ResolveJavaFormatJar(t.TempDir()); got != "" {
		t.Fatalf("a repo with no jar must resolve to nothing, got %q", got)
	}
}

func TestJavaFmtAdapterIsUnavailableWithoutJar(t *testing.T) {
	t.Setenv("JAVA_FMT_JAR", "")
	adapter := &JavaFmtAdapter{}
	if adapter.Available(".") {
		t.Fatal("a repo with no jar must report the check as unavailable")
	}
}

// A parse error goes to stderr with empty stdout, so a broken file is not a
// formatting diagnostic: the compiler is what has to report that.
func TestJavaFmtAdapterSkipsABrokenFile(t *testing.T) {
	jar := requireJavaFormatJar(t)
	dir := t.TempDir()
	writeFileOrFail(t, filepath.Join(dir, "Broken.java"),
		"package demo;\n\npublic class Broken {\n  int x() { return 1 }\n}\n")
	adapter := &JavaFmtAdapter{JarPath: jar}
	diagnostics, err := adapter.Run(context.Background(), Request{
		WorkDir: dir,
		Ranges:  map[string][]LineRange{"Broken.java": {{Start: 4, End: 4}}},
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(diagnostics) != 0 {
		t.Fatalf("a file the formatter cannot parse reports nothing, got %+v", diagnostics)
	}
}

// requireJavaFormatJar resolves the formatter jar or skips the test: the tool
// is a jar, not a binary on PATH, so it is present only when a repo pins one
// (or JAVA_FMT_JAR names one).
func requireJavaFormatJar(t *testing.T) string {
	t.Helper()
	if resolveBinary(".", "java") == "" {
		t.Skip("java not installed")
	}
	jar := ResolveJavaFormatJar(".")
	if jar == "" {
		t.Skip("google-java-format jar not available; set JAVA_FMT_JAR")
	}
	return jar
}
