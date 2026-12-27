package verify

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"hex/internal/config"
)

// jdtls is a directory of OSGi bundles, so the command line is what carries the
// application id, the product and the workspace; get any of them wrong and the
// launch fails before a single diagnostic.
func TestJdtlsArgsCarryApplicationProductAndWorkspace(t *testing.T) {
	t.Setenv("HEX_DATA_DIR", t.TempDir())
	args := jdtlsArgs("/opt/jdtls/plugins/launcher.jar", "/opt/jdtls/config_linux", "/repo")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-Declipse.application=org.eclipse.jdt.ls.core.id1",
		"-Dosgi.bundles.defaultStartLevel=4",
		"-Declipse.product=org.eclipse.jdt.ls.core.product",
		"-Djava.import.generatesMetadataFilesAtProjectRoot=false",
		"--add-modules=ALL-SYSTEM",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in %v", want, args)
		}
	}
	// The protocol log carries the whole session to stderr, which this client
	// discards: it is I/O nothing reads, so it must not come back.
	for _, unwanted := range []string{"-Dlog.protocol=true", "-Dlog.level=ALL"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("%q is logged to a stream nobody reads: %v", unwanted, args)
		}
	}
	// The launcher takes its jar, configuration and data dir as bare flags
	// after the -jar, in that order, with nothing trailing.
	tail := args[len(args)-6:]
	want_tail := []string{
		"-jar", "/opt/jdtls/plugins/launcher.jar",
		"-configuration", "/opt/jdtls/config_linux",
		"-data", jdtlsWorkspaceDir("/repo"),
	}
	if strings.Join(tail, " ") != strings.Join(want_tail, " ") {
		t.Fatalf("expected %v, got %v", want_tail, tail)
	}
}

// lombok is attached as a java agent only when Hex's data dir holds one: a
// missing jar must not fail the launch, and a present one must not be missed.
func TestJdtlsArgsAttachLombokOnlyWhenPresent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HEX_DATA_DIR", dir)
	if args := jdtlsArgs("launcher.jar", "config", "/repo"); strings.Contains(
		strings.Join(args, " "), "-javaagent:") {
		t.Fatalf("no lombok jar must mean no agent: %v", args)
	}
	lombok := filepath.Join(dir, "jdtls", "lombok.jar")
	writeAt(t, lombok, "jar")
	args := jdtlsArgs("launcher.jar", "config", "/repo")
	index := -1
	for position, arg := range args {
		if arg == "-javaagent:"+lombok {
			index = position
		}
	}
	if index < 0 {
		t.Fatalf("expected the lombok agent in %v", args)
	}
	if index > len(args)-7 {
		t.Fatalf("the agent must precede the -jar: %v", args)
	}
}

// A repackaged install renames the equinox launcher without its version, so
// both shapes resolve; two versioned jars must pick a stable one.
func TestJdtlsLauncherJarAcceptsBothNames(t *testing.T) {
	versioned := t.TempDir()
	writeAt(t, filepath.Join(versioned, "plugins",
		"org.eclipse.equinox.launcher_1.6.900.v20240613-2009.jar"), "jar")
	if got := jdtlsLauncherJar(versioned); !strings.HasSuffix(
		got, "org.eclipse.equinox.launcher_1.6.900.v20240613-2009.jar") {
		t.Fatalf("expected the versioned launcher, got %q", got)
	}

	named := t.TempDir()
	want := filepath.Join(named, "plugins", "org.eclipse.equinox.launcher.jar")
	writeAt(t, want, "jar")
	if got := jdtlsLauncherJar(named); got != want {
		t.Fatalf("expected the unversioned launcher, got %q", got)
	}

	// An upgrade can leave two versioned jars behind; the choice must not
	// wander between runs.
	two := t.TempDir()
	writeAt(t, filepath.Join(two, "plugins",
		"org.eclipse.equinox.launcher_1.6.900.jar"), "jar")
	writeAt(t, filepath.Join(two, "plugins",
		"org.eclipse.equinox.launcher_1.5.100.jar"), "jar")
	first := jdtlsLauncherJar(two)
	if first != jdtlsLauncherJar(two) {
		t.Fatalf("the launcher choice must be stable")
	}
	if !strings.HasSuffix(first, "_1.5.100.jar") {
		t.Fatalf("expected the sorted-first jar, got %q", first)
	}
}

// An empty or launcherless directory is not an install: resolveJDTLSHome has to
// distinguish the two, so a stray directory cannot shadow a real one.
func TestJdtlsLauncherJarIsEmptyWithoutAnInstall(t *testing.T) {
	if got := jdtlsLauncherJar(t.TempDir()); got != "" {
		t.Fatalf("a directory with no plugins must resolve to nothing, got %q", got)
	}
	if got := jdtlsLauncherJar(""); got != "" {
		t.Fatalf("no install path must resolve to nothing, got %q", got)
	}
}

func TestJdtlsConfigDirPicksTheInstallForThisOS(t *testing.T) {
	home := t.TempDir()
	names := map[string]string{
		"linux": "config_linux", "darwin": "config_mac", "windows": "config_win",
	}
	for _, name := range names {
		if err := os.MkdirAll(filepath.Join(home, name), 0o755); err != nil {
			t.Fatalf("mkdir failed: %v", err)
		}
	}
	name, known := names[runtime.GOOS]
	got := jdtlsConfigDir(home)
	if !known {
		if got != "" {
			t.Fatalf("an unknown OS has no configuration, got %q", got)
		}
		return
	}
	if got != filepath.Join(home, name) {
		t.Fatalf("expected %q, got %q", filepath.Join(home, name), got)
	}
	if got := jdtlsConfigDir(t.TempDir()); got != "" {
		t.Fatalf("an install with no configuration must resolve to nothing, got %q", got)
	}
}

// The project path is hashed so two projects of the same name cannot share one
// jdtls index, and the same project always lands back in its own.
func TestJdtlsWorkspaceDirHashesProjectPath(t *testing.T) {
	data := t.TempDir()
	t.Setenv("HEX_DATA_DIR", data)
	one := jdtlsWorkspaceDir("/repo/one")
	if again := jdtlsWorkspaceDir("/repo/one"); again != one {
		t.Fatalf("the same project must map to one workspace: %q vs %q", again, one)
	}
	if other := jdtlsWorkspaceDir("/repo/two"); other == one {
		t.Fatalf("two projects must not share a workspace: %q", one)
	}
	root := filepath.Join(data, "jdtls", "workspace")
	if filepath.Dir(one) != root {
		t.Fatalf("expected a workspace under %q, got %q", root, one)
	}
	// The name must be the hash, not the project's own name, or a move would
	// look like the same workspace.
	if strings.Contains(filepath.Base(one), "one") {
		t.Fatalf("the workspace name must be a hash, got %q", one)
	}
}

// jdtls refuses to start when its platform metadata has nowhere to go, so the
// launcher creates the workspace before returning the command.
func TestJdtlsLaunchCreatesTheWorkspaceAndFindsTheJDK(t *testing.T) {
	jdtls_home := fakeJdtlsInstall(t)
	data := t.TempDir()
	setJDTLSConfig(t, map[string]config.LSPServer{"jdtls": {Home: jdtls_home}})
	t.Setenv("HEX_DATA_DIR", data)
	t.Setenv("SDKMAN_DIR", t.TempDir())
	home := fakeJDK(t, "21.0.4-tem")
	t.Setenv("JAVA_HOME", home)
	work_dir := t.TempDir()

	launch, ok := jdtlsLaunch(work_dir)
	if !ok {
		t.Fatal("expected a launcher for an install, a JDK and a data dir")
	}
	if launch.Command != fakeJavaPath(home) {
		t.Fatalf("expected the JDK's own java %q, got %q", fakeJavaPath(home), launch.Command)
	}
	if !strings.Contains(strings.Join(launch.Args, " "), "-data "+jdtlsWorkspaceDir(work_dir)) {
		t.Fatalf("expected the workspace in %v", launch.Args)
	}
	if info, err := os.Stat(jdtlsWorkspaceDir(work_dir)); err != nil || !info.IsDir() {
		t.Fatalf("the workspace must exist after the launch is built: %v", err)
	}
}

func TestJdtlsLaunchSkipsAnInstallWithoutAConfiguration(t *testing.T) {
	jdtls_home := t.TempDir()
	writeAt(t, filepath.Join(jdtls_home, "plugins",
		"org.eclipse.equinox.launcher.jar"), "jar")
	setJDTLSConfig(t, map[string]config.LSPServer{"jdtls": {Home: jdtls_home}})
	t.Setenv("HEX_DATA_DIR", t.TempDir())
	t.Setenv("SDKMAN_DIR", t.TempDir())
	t.Setenv("JAVA_HOME", fakeJDK(t, "21.0.4-tem"))
	if _, ok := jdtlsLaunch(t.TempDir()); ok {
		t.Fatal("an install with no configuration for this OS must be skipped")
	}
}

// A candidate below Java 21 only buys a start failure, so it is rejected and
// the next candidate is tried.
func TestJdtlsJavaGatesOnJava21(t *testing.T) {
	if got := jdtlsJava(fakeJDK(t, "17.0.9-amzn")); got != "" {
		t.Fatalf("a JDK below 21 must be rejected, got %q", got)
	}
	home := fakeJDK(t, "21.0.4-tem")
	if got := jdtlsJava(home); got != fakeJavaPath(home) {
		t.Fatalf("a JDK at 21 must be accepted, got %q", got)
	}
}

// "current" is a symlink to whichever candidate sdkman selected, so the version
// has to be read through it rather than from the link's own name.
func TestJdtlsJavaReadsTheVersionThroughASymlink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "current")
	if err := os.Symlink(fakeJDK(t, "21.0.4-tem"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got := jdtlsJava(link); got == "" {
		t.Fatal("the version must be read through the symlink")
	}
	if err := os.Remove(link); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	if err := os.Symlink(fakeJDK(t, "17.0.9-amzn"), link); err != nil {
		t.Fatalf("symlink failed: %v", err)
	}
	if got := jdtlsJava(link); got != "" {
		t.Fatalf("a symlink to a JDK below 21 must be rejected, got %q", got)
	}
}

func TestJavaMajorReadsLeadingVersionDigits(t *testing.T) {
	cases := map[string]uint32{
		"25.0.3-amzn": 25,
		"21":          21,
		"17.0.9-tem":  17,
		"current":     0,
		"":            0,
	}
	for version, want := range cases {
		if got := javaMajor(version); got != want {
			t.Fatalf("javaMajor(%q) = %d, want %d", version, got, want)
		}
	}
}

// sdkman keeps a version active for a project's whole subtree, so a build file
// below the directory holding .sdkmanrc sees the same JDK.
func TestSdkmanRCJavaVersionWalksUpToParentDir(t *testing.T) {
	root := t.TempDir()
	writeAt(t, filepath.Join(root, ".sdkmanrc"),
		"# pinned for the repo\njava=21.0.3-tem\n")
	nested := filepath.Join(root, "service", "app")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	if got := sdkmanRCJavaVersion(nested); got != "21.0.3-tem" {
		t.Fatalf("expected the parent's pin, got %q", got)
	}
	// A nearer pin wins, which is how sdkman resolves it.
	writeAt(t, filepath.Join(root, "service", ".sdkmanrc"), "java=21.0.5-tem\n")
	if got := sdkmanRCJavaVersion(nested); got != "21.0.5-tem" {
		t.Fatalf("the nearest pin must win, got %q", got)
	}
	if got := sdkmanRCJavaVersion(""); got != "" {
		t.Fatalf("no work dir has no pin, got %q", got)
	}
}

func TestSdkmanRCVersionInIgnoresCommentsAndOtherCandidates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".sdkmanrc")
	writeAt(t, path, strings.Join([]string{
		"# java=17.0.9-amzn",
		"kotlin=2.1.0",
		"java = 21.0.3-tem  # trailing comment",
		"maven=3.9.9",
	}, "\n"))
	if got := sdkmanRCVersionIn(path); got != "21.0.3-tem" {
		t.Fatalf("expected the java line only, got %q", got)
	}
	if got := sdkmanRCVersionIn(filepath.Join(dir, "absent")); got != "" {
		t.Fatalf("a missing .sdkmanrc must resolve to nothing, got %q", got)
	}
}

// The candidate walk is the whole of resolution: a pinned JDK below 21 is
// passed over in favour of the next candidate rather than returned.
func TestResolveJavaBinaryPassesOverAnOldPin(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SDKMAN_DIR", root)
	t.Setenv("JAVA_HOME", "")
	base := filepath.Join(root, "sdkman", "candidates", "java")
	t.Setenv("SDKMAN_DIR", filepath.Join(root, "sdkman"))
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	fakeJDKAt(t, base, "17.0.9-tem")
	selected := fakeJDKAt(t, base, "21.0.4-tem")
	if err := os.Symlink(selected, filepath.Join(base, "current")); err != nil {
		t.Fatalf("symlink failed: %v", err)
	}
	work_dir := t.TempDir()
	// The pin names a JDK that is installed but too old to start jdtls.
	writeAt(t, filepath.Join(work_dir, ".sdkmanrc"), "java=17.0.9-tem\n")
	got := resolveJavaBinary(work_dir)
	if got != filepath.Join(base, "current", "bin", "java") {
		t.Fatalf("expected sdkman's current JDK, got %q", got)
	}
}

// fakeJdtlsInstall lays out an install the way the release tarball does: a
// plugins directory holding the equinox launcher, and one configuration per OS.
func fakeJdtlsInstall(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	writeAt(t, filepath.Join(home, "plugins",
		"org.eclipse.equinox.launcher_1.6.900.v20240613-2009.jar"), "jar")
	if err := os.MkdirAll(filepath.Join(home, "config_linux"), 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, "config_mac"), 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, "config_win"), 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	return home
}

// fakeJDK lays out a JAVA_HOME-shaped directory whose name carries the version,
// the way sdkman names its candidates. It lives in a fresh temp dir, so a test
// cannot pick up a JDK the machine happens to have installed. It returns the
// home; fakeJavaPath is the executable inside it.
func fakeJDK(t *testing.T, version string) string {
	t.Helper()
	return fakeJDKAt(t, t.TempDir(), version)
}

// fakeJDKAt is fakeJDK in a directory the caller names, so a candidate can be
// placed beside its siblings the way sdkman lays them out.
func fakeJDKAt(t *testing.T, parent string, version string) string {
	t.Helper()
	home := filepath.Join(parent, version)
	writeAt(t, fakeJavaPath(home), "#!/bin/sh\n")
	return home
}

// fakeJavaPath is the java executable inside a JDK home.
func fakeJavaPath(home string) string {
	name := "java"
	if runtime.GOOS == "windows" {
		name = "java.exe"
	}
	return filepath.Join(home, "bin", name)
}

// writeAt writes body into path, creating whatever directory the fixture's
// layout implies: an install, a candidate and a JDK home do not exist until
// the test makes them.
func writeAt(t *testing.T, path string, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileOrFail(t, path, body)
}

// setJDTLSConfig points the verify settings at a jdtls install for one test.
// The settings are read once per process, so a test writes them directly rather
// than through a config file every other test would then share.
func setJDTLSConfig(t *testing.T, servers map[string]config.LSPServer) {
	t.Helper()
	verify_settings_once.Do(func() {})
	saved := verify_settings
	verify_settings.servers = servers
	t.Cleanup(func() { verify_settings = saved })
}
