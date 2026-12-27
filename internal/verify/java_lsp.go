package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"hex/internal/config"
)

// min_jdtls_java_major is the JDK jdtls needs: it refuses to start on anything
// older, so picking a candidate below this only buys a start failure.
const min_jdtls_java_major uint32 = 21

// jdtlsLaunch builds the jdtls command line for one project. ok is false when
// no install or no usable JDK is found, which the caller reports as a skipped
// check rather than a failure.
//
// jdtls needs a launcher rather than a plain command: it is a directory of
// OSGi bundles, not an executable, and the JDK that starts it has to be both
// new enough and the one the project asked for.
func jdtlsLaunch(work_dir string) (lspLaunch, bool) {
	home := resolveJDTLSHome()
	launcher := jdtlsLauncherJar(home)
	config_dir := jdtlsConfigDir(home)
	java := resolveJavaBinary(work_dir)
	if launcher == "" || config_dir == "" || java == "" {
		return lspLaunch{}, false
	}
	// jdtls writes its platform metadata into the data directory and fails to
	// start when it is missing, so the launcher creates it first.
	if err := os.MkdirAll(jdtlsWorkspaceDir(work_dir), 0o755); err != nil {
		return lspLaunch{}, false
	}
	return lspLaunch{Command: java, Args: jdtlsArgs(launcher, config_dir, work_dir)}, true
}

// jdtlsArgs is the argument set jdtls is started with: the flags the jdtlsw
// wrapper this replaces carried, minus its hardcoded JDK, its editor-owned
// directories, and its protocol logging.
//
// -Dlog.protocol=true and -Dlog.level=ALL write the whole protocol log to
// stderr, and this client discards stderr: on a cold start that is hundreds of
// kilobytes of formatting and writing for output nothing ever reads.
func jdtlsArgs(launcher string, config_dir string, work_dir string) []string {
	args := []string{
		"-Declipse.application=org.eclipse.jdt.ls.core.id1",
		"-Dosgi.bundles.defaultStartLevel=4",
		"-Declipse.product=org.eclipse.jdt.ls.core.product",
		// Keep the generated .project/.classpath out of the project root: they
		// would land in the working tree and be charged to the block's diff.
		"-Djava.import.generatesMetadataFilesAtProjectRoot=false",
		"-Djava.project.outputPath=build",
		"-Xms1g",
		"-Xmx2G",
		"--add-modules=ALL-SYSTEM",
		"--add-opens", "java.base/java.util=ALL-UNNAMED",
		"--add-opens", "java.base/java.lang=ALL-UNNAMED",
	}
	if lombok := filepath.Join(jdtlsDataDir(), "lombok.jar"); isRegularFile(lombok) {
		// lombok is near-universal in the projects this runs on, and without
		// the agent every annotated member reads as a compile error.
		args = append(args, "-javaagent:"+lombok)
	}
	return append(args,
		"-jar", launcher,
		"-configuration", config_dir,
		"-data", jdtlsWorkspaceDir(work_dir),
	)
}

// resolveJDTLSHome finds a jdtls install. An install is a directory, so a
// binary on PATH is not enough: the launcher jar inside it has to be there.
//
// A config entry naming one wins, then the places an install usually sits. The
// config path is the same lsp.jdtls.command a project would use to repoint the
// launcher, so there is one way to say where jdtls lives rather than a config
// key and an environment variable that disagree.
func resolveJDTLSHome() string {
	candidates := []string{configuredJDTLSHome()}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".local", "share", "jdtls"))
	}
	candidates = append(candidates, "/opt/homebrew/opt/jdtls/libexec")
	for _, candidate := range candidates {
		if candidate != "" && jdtlsLauncherJar(candidate) != "" {
			return candidate
		}
	}
	return ""
}

// jdtlsLauncherJar finds the equinox launcher inside an install. A repackaged
// install renames it without the version, so both shapes are accepted.
func jdtlsLauncherJar(jdtls_home string) string {
	plugins := filepath.Join(jdtls_home, "plugins")
	named := filepath.Join(plugins, "org.eclipse.equinox.launcher.jar")
	if isRegularFile(named) {
		return named
	}
	matches, err := filepath.Glob(filepath.Join(plugins, "org.eclipse.equinox.launcher_*.jar"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	// One versioned launcher per install, but sorting keeps the choice stable
	// if an upgrade left two behind.
	sort.Strings(matches)
	return matches[0]
}

// jdtlsConfigDir picks the OSGi configuration the install ships for this OS.
func jdtlsConfigDir(jdtls_home string) string {
	names := map[string]string{
		"linux": "config_linux", "darwin": "config_mac", "windows": "config_win",
	}
	name, ok := names[runtime.GOOS]
	if !ok {
		return ""
	}
	dir := filepath.Join(jdtls_home, name)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// jdtlsDataDir is where Hex keeps everything jdtls needs of its own: the
// per-project workspaces and an optional lombok jar, under Hex's data
// directory rather than an editor's.
func jdtlsDataDir() string {
	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		data_dir = os.TempDir()
	}
	return filepath.Join(data_dir, "jdtls")
}

// jdtlsWorkspaceDir is the per-project workspace jdtls keeps its index in. The
// project path is hashed so two projects of the same name cannot collide.
func jdtlsWorkspaceDir(work_dir string) string {
	abs_path, err := filepath.Abs(work_dir)
	if err != nil {
		abs_path = work_dir
	}
	sum := sha256.Sum256([]byte(abs_path))
	return filepath.Join(jdtlsDataDir(), "workspace", hex.EncodeToString(sum[:8]))
}

// resolveJavaBinary picks the java that starts jdtls. A project's .sdkmanrc
// pins its version and wins; otherwise sdkman's current selection is used —
// which is the newest JDK the user installed — then $JAVA_HOME, then PATH.
func resolveJavaBinary(work_dir string) string {
	for _, home := range []string{
		sdkmanJavaHome(sdkmanRCJavaVersion(work_dir)),
		sdkmanJavaHome("current"),
		strings.TrimSpace(os.Getenv("JAVA_HOME")),
	} {
		if java := jdtlsJava(home); java != "" {
			return java
		}
	}
	return resolveBinary(work_dir, "java")
}

// sdkmanJavaHome is one sdkman java candidate directory, empty when sdkman is
// not installed.
func sdkmanJavaHome(version string) string {
	if version == "" {
		return ""
	}
	root := strings.TrimSpace(os.Getenv("SDKMAN_DIR"))
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		root = filepath.Join(home, ".sdkman")
	}
	return filepath.Join(root, "candidates", "java", version)
}

// jdtlsJava is the java in a JAVA_HOME-shaped directory, when that directory's
// version is new enough to start jdtls. The version comes from the directory
// name, which is how sdkman names its candidates ("25.0.3-amzn"); "current" is
// a symlink to one of them.
func jdtlsJava(home string) string {
	if home == "" {
		return ""
	}
	resolved := home
	if target, err := filepath.EvalSymlinks(home); err == nil {
		resolved = target
	}
	java := javaIn(home)
	if java == "" || javaMajor(filepath.Base(resolved)) < min_jdtls_java_major {
		return ""
	}
	return java
}

// javaIn is the java executable inside a JAVA_HOME-shaped directory.
func javaIn(home string) string {
	if home == "" {
		return ""
	}
	name := "java"
	if runtime.GOOS == "windows" {
		name = "java.exe"
	}
	path := filepath.Join(home, "bin", name)
	if !isRegularFile(path) {
		return ""
	}
	return path
}

// javaMajor reads the leading version number out of a candidate's name:
// "25.0.3-amzn" is 25, and a name that does not start with a number is 0.
func javaMajor(version string) uint32 {
	digits := version
	for index, char := range version {
		if char < '0' || char > '9' {
			digits = version[:index]
			break
		}
	}
	value, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return 0
	}
	return uint32(value)
}

// sdkmanRCJavaVersion reads the java version a project pins in .sdkmanrc,
// checking the project first and then its parents: sdkman keeps a version
// active for a project's whole subtree, so a build file below the directory
// naming the version sees the same JDK.
func sdkmanRCJavaVersion(work_dir string) string {
	if work_dir == "" {
		return ""
	}
	dir, err := filepath.Abs(work_dir)
	if err != nil {
		return ""
	}
	for {
		if version := sdkmanRCVersionIn(filepath.Join(dir, ".sdkmanrc")); version != "" {
			return version
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// sdkmanRCVersionIn reads the "java=<version>" line of one .sdkmanrc, ignoring
// comments and whitespace the way sdkman normalises them.
func sdkmanRCVersionIn(path string) string {
	content, ok, err := readBoundedFile(path, file_bytes_max)
	if err != nil || !ok {
		return ""
	}
	for _, line := range strings.Split(content, "\n") {
		if index := strings.Index(line, "#"); index >= 0 {
			line = line[:index]
		}
		name, version, found := strings.Cut(strings.TrimSpace(line), "=")
		if found && strings.TrimSpace(name) == "java" {
			return strings.TrimSpace(version)
		}
	}
	return ""
}

// isRegularFile reports whether path is a file rather than a directory or
// nothing at all.
func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
