package cli

import (
	"archive/zip"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/bcdock/cli/internal/output"
	"github.com/spf13/cobra"
)

var alCmd = &cobra.Command{
	Use:     "al",
	GroupID: "core",
	Short:   "Compile AL projects and run their tests against a BC env",
	Long: `Run alc.exe versioned to a specific BC environment, by extracting the
ALLanguage.vsix that BcContainerHelper bundled with that env's BC platform.

The vsix is served anonymously by every BC container on its downloads endpoint
(env.downloadsUrl/ALLanguage.vsix) - same binary BcContainerHelper unpacks
during container setup, so it's always version-matched to the env's platform.
For a BC 29 env the compiler needs the .NET 10 runtime on this machine.

'al test' runs a published test app's test codeunits on the env (BC 28+,
needs a .NET 8+ runtime for Microsoft's altool).

Exit codes:
  0   ok
  1   general error`,
	Example: `  bcdock al compile --env my-env
  bcdock al test build/MyTests_1.0.0.0.app --env my-env`,
}

var alCompileCmd = &cobra.Command{
	Use:   "compile",
	Short: "Compile an AL project using the env-matched alc",
	Long: `Download the env's bundled AL Language extension (cached), extract the
matching alc binary, and run it against the AL project.

Caching: the vsix is keyed by the env's platformVersion (falling back to
bcVersion when null) and stored under ${BCDOCK_AL_CACHE:-$XDG_CACHE_HOME/bcdock/al-vsix}.
Re-use across envs on the same BC platform is automatic. Use --refresh to
force re-download.

Code cops: --cop names one of CodeCop, AppSourceCop, PerTenantExtensionCop
or UICop (repeat it, or comma-separate). Each resolves to its analyzer inside
the same extracted vsix as the compiler, so the cops always match the env's
platform. A ruleset or a third-party analyzer goes after '--' as
/ruleset:FILE or /analyzer:DLL.

.NET: from BC 29 the compiler runs on .NET, so compiling for a BC 29 env needs
the .NET 10 runtime on this machine. Check with 'dotnet --list-runtimes';
install from https://dotnet.microsoft.com/download/dotnet/10.0. BC 28 and older
need nothing installed.

Args after a literal '--' are forwarded verbatim to alc, so anything alc
supports (e.g. /generatecode, /analyzer, /ruleset) goes through unmodified.

Exit codes:
  0   ok
  1   general error (compile failed, download failed, env not running, .NET runtime missing)
  3   auth failure (missing or invalid token)
  5   environment not found`,
	Example: `  bcdock al compile --env my-env
  bcdock al compile --env my-env --out build/MyApp_1.0.0.0.app
  bcdock al compile --env my-env --refresh
  bcdock al compile --env my-env --cop CodeCop --cop UICop
  bcdock al compile --env my-env --cop AppSourceCop -- /ruleset:my.ruleset.json
  bcdock al compile --env my-env -- /generatecode+ /errorlog:build/diag.log`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		r := GetResolved(cmd)

		envArg, _ := cmd.Flags().GetString("env")
		project, _ := cmd.Flags().GetString("project")
		packageCache, _ := cmd.Flags().GetString("package-cache")
		out, _ := cmd.Flags().GetString("out")
		refresh, _ := cmd.Flags().GetBool("refresh")
		insecure, _ := cmd.Flags().GetBool("insecure")
		timeout, _ := cmd.Flags().GetDuration("timeout")
		copNames, _ := cmd.Flags().GetStringSlice("cop")

		if envArg == "" {
			return fmt.Errorf("--env is required (the env whose BC platform's alc to use)")
		}
		cops, err := parseCops(copNames)
		if err != nil {
			return err
		}

		id, err := resolveEnvID(cmd.Context(), r.Client, envArg)
		if err != nil {
			return err
		}
		var env environment
		if err := r.Client.Do(cmd.Context(), http.MethodGet, "/api/v1/environments/"+id, nil, &env); err != nil {
			return err
		}
		if env.DownloadsUrl == nil || *env.DownloadsUrl == "" {
			return fmt.Errorf("environment %q has no downloads URL (status: %s) - env must be running",
				envArg, env.Status)
		}

		alc, err := ensureEnvALC(cmd.Context(), r.Printer, env, refresh, insecure, timeout)
		if err != nil {
			return err
		}

		analyzers, err := copAnalyzerArgs(alc.BinDir, cops)
		if err != nil {
			return err
		}

		alcArgs := buildALCArgs(project, packageCache, out, append(analyzers, args...))
		c, err := alc.command(cmd.Context(), env.BcVersion, alcArgs)
		if err != nil {
			return err
		}
		r.Printer.Info("Running %s", strings.Join(c.Args, " "))
		// Route through the printer so test capture and `--output` plumbing work.
		// On a TTY these are os.Stdout/os.Stderr (set by cobra), so streaming is real-time.
		c.Stdout = r.Printer.W
		c.Stderr = r.Printer.Err
		c.Stdin = os.Stdin
		return c.Run()
	},
}

// buildALCArgs assembles the alc.exe invocation. Anything after `--` (passthrough)
// is appended verbatim so users can reach alc flags we don't model directly.
func buildALCArgs(project, packageCache, out string, passthrough []string) []string {
	a := []string{}
	if project != "" {
		a = append(a, "/project:"+project)
	}
	if packageCache != "" {
		a = append(a, "/packagecachepath:"+packageCache)
	}
	if out != "" {
		a = append(a, "/out:"+out)
	}
	a = append(a, passthrough...)
	return a
}

// knownCops maps the cop names AL-Go and BcContainerHelper use (EnableCodeCop, ...)
// to the analyzer each loads, in the order BcContainerHelper adds them.
var knownCops = []struct{ name, dll string }{
	{"CodeCop", "Microsoft.Dynamics.Nav.CodeCop.dll"},
	{"AppSourceCop", "Microsoft.Dynamics.Nav.AppSourceCop.dll"},
	{"PerTenantExtensionCop", "Microsoft.Dynamics.Nav.PerTenantExtensionCop.dll"},
	{"UICop", "Microsoft.Dynamics.Nav.UICop.dll"},
}

// parseCops validates --cop names (case-insensitive) before anything is downloaded
// and returns their analyzer file names in a stable order, each once.
func parseCops(names []string) ([]string, error) {
	want := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		found := false
		for _, c := range knownCops {
			if strings.EqualFold(n, c.name) {
				want[c.name] = true
				found = true
			}
		}
		if !found {
			valid := make([]string, len(knownCops))
			for i, c := range knownCops {
				valid[i] = c.name
			}
			return nil, fmt.Errorf("unknown --cop %q (valid: %s)", n, strings.Join(valid, ", "))
		}
	}
	var dlls []string
	for _, c := range knownCops {
		if want[c.name] {
			dlls = append(dlls, c.dll)
		}
	}
	return dlls, nil
}

// copAnalyzerArgs turns the chosen cops into /analyzer: arguments pointing into the
// extracted vsix's bin folder. Analyzers.Common goes first when present, as
// BcContainerHelper does, because the cops load through it. No cops, no arguments.
func copAnalyzerArgs(binDir string, dlls []string) ([]string, error) {
	if len(dlls) == 0 {
		return nil, nil
	}
	dir := filepath.Join(binDir, "Analyzers")
	if _, err := os.Stat(dir); err != nil {
		dir = binDir // older extensions ship the analyzers beside the compiler
	}
	var a []string
	if common := filepath.Join(dir, "Microsoft.Dynamics.Nav.Analyzers.Common.dll"); fileExists(common) {
		a = append(a, "/analyzer:"+common)
	}
	for _, dll := range dlls {
		p := filepath.Join(dir, dll)
		if !fileExists(p) {
			return nil, fmt.Errorf("%s not found in the env's AL Language extension (%s); try --refresh", dll, dir)
		}
		a = append(a, "/analyzer:"+p)
	}
	return a, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// ensureEnvALC downloads + extracts ALLanguage.vsix for the given env (cached)
// and returns the compiler inside it.
func ensureEnvALC(ctx context.Context, p *output.Printer, env environment, refresh, insecure bool, timeout time.Duration) (envALC, error) {
	cacheKey := derefStr(env.PlatformVersion)
	if cacheKey == "" {
		cacheKey = env.BcVersion
	}
	if cacheKey == "" {
		return envALC{}, fmt.Errorf("env has neither platformVersion nor bcVersion - cannot key cache")
	}

	cacheDir := alVsixCacheDir(cacheKey)
	extDir := filepath.Join(cacheDir, "extension")

	if !refresh {
		if alc, err := findALC(extDir); err == nil {
			return alc, nil
		}
	}

	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return envALC{}, fmt.Errorf("create cache dir: %w", err)
	}

	vsixURL := strings.TrimRight(*env.DownloadsUrl, "/") + "/ALLanguage.vsix"
	vsixPath := filepath.Join(cacheDir, "ALLanguage.vsix")

	p.Info("Fetching env-matched alc (BC %s) from %s", cacheKey, vsixURL)
	if err := downloadFile(ctx, vsixURL, vsixPath, insecure, timeout); err != nil {
		return envALC{}, fmt.Errorf("download vsix: %w", err)
	}

	p.Info("Extracting %s → %s", filepath.Base(vsixPath), cacheDir)
	if err := extractZip(vsixPath, cacheDir); err != nil {
		return envALC{}, fmt.Errorf("extract vsix: %w", err)
	}

	alc, err := findALC(extDir)
	if err != nil {
		return envALC{}, fmt.Errorf("alc not found at %s after extraction (vsix layout changed?): %w", filepath.Join(extDir, alcSubpath()), err)
	}

	// vsix entries don't preserve POSIX exec bits - set them on the unix binaries.
	if runtime.GOOS != "windows" && !alc.ManagedDLL {
		_ = os.Chmod(alc.Path, 0o755)
	}

	return alc, nil
}

// envALC is the compiler found in an unpacked vsix.
type envALC struct {
	Path       string // the alc executable, or alc.dll
	BinDir     string // extension/bin, where the analyzers are looked up
	ManagedDLL bool   // Path is alc.dll and runs through dotnet
}

// findALC picks the compiler by what the unpacked extension holds, not by BC
// version. Up to BC 28 it ships one self-contained alc per OS (alcSubpath). The
// BC 29 extension (AL 18) is flat: bin/alc.dll for every OS, run through dotnet.
func findALC(extDir string) (envALC, error) {
	binDir := filepath.Join(extDir, "bin")
	native := filepath.Join(extDir, alcSubpath())
	_, err := os.Stat(native)
	if err == nil {
		return envALC{Path: native, BinDir: binDir}, nil
	}
	if dll := filepath.Join(binDir, "alc.dll"); fileExists(dll) {
		return envALC{Path: dll, BinDir: binDir, ManagedDLL: true}, nil
	}
	return envALC{}, err
}

// command builds the alc invocation. For alc.dll it first checks that a .NET
// runtime the compiler can run on is installed.
func (a envALC) command(ctx context.Context, bcVersion string, args []string) (*exec.Cmd, error) {
	if !a.ManagedDLL {
		return exec.CommandContext(ctx, a.Path, args...), nil
	}
	rollForward, err := checkALCRuntime(ctx, a.Path, bcVersion)
	if err != nil {
		return nil, err
	}
	c := exec.CommandContext(ctx, "dotnet", append([]string{a.Path}, args...)...)
	if rollForward {
		c.Env = append(os.Environ(), "DOTNET_ROLL_FORWARD=Major")
	}
	return c, nil
}

// checkALCRuntime compares what alc.runtimeconfig.json asks for with the installed
// runtimes. Unlike altool, alc does not need ASP.NET Core. rollForward is true
// when only a newer major is installed, which dotnet uses only when told to.
func checkALCRuntime(ctx context.Context, dll, bcVersion string) (rollForward bool, err error) {
	cfgPath := strings.TrimSuffix(dll, ".dll") + ".runtimeconfig.json"
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return false, fmt.Errorf("read the AL compiler's .NET requirement: %w; try --refresh", err)
	}
	var cfg struct {
		RuntimeOptions struct {
			Framework struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"framework"`
		} `json:"runtimeOptions"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return false, fmt.Errorf("read the AL compiler's .NET requirement from %s: %w; try --refresh", cfgPath, err)
	}
	need := cfg.RuntimeOptions.Framework
	majorText, _, _ := strings.Cut(need.Version, ".")
	major, err := strconv.Atoi(majorText)
	if err != nil || need.Name == "" {
		return false, fmt.Errorf("no .NET runtime version in %s; try --refresh", cfgPath)
	}

	found := "'dotnet' was not found"
	if listing, err := exec.CommandContext(ctx, "dotnet", "--list-runtimes").Output(); err == nil {
		majors := parseFrameworkMajors(string(listing))[need.Name]
		newer := false
		var have []string
		for _, m := range majors {
			if m == major {
				return false, nil
			}
			newer = newer || m > major
			have = append(have, strconv.Itoa(m))
		}
		if newer {
			return true, nil
		}
		found = "no .NET runtime was found"
		if len(have) > 0 {
			found = "only .NET " + strings.Join(have, ", ") + " was found"
		}
	}
	return false, fmt.Errorf("the AL compiler for BC %s runs on .NET and needs the .NET %d runtime, and %s: install it from https://dotnet.microsoft.com/download/dotnet/%d.0, then check 'dotnet --list-runtimes'",
		bcVersion, major, found, major)
}

// alcSubpath returns the platform-specific path inside the unpacked vsix, up to
// BC 28: extension/bin/{linux|darwin|win32}/alc[.exe]
func alcSubpath() string {
	switch runtime.GOOS {
	case "windows":
		return filepath.Join("bin", "win32", "alc.exe")
	case "darwin":
		return filepath.Join("bin", "darwin", "alc")
	default: // linux + bsd-likes
		return filepath.Join("bin", "linux", "alc")
	}
}

func alVsixCacheDir(version string) string {
	if env := os.Getenv("BCDOCK_AL_CACHE"); env != "" {
		return filepath.Join(env, version)
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = filepath.Join(os.TempDir(), "bcdock-cache")
	}
	return filepath.Join(base, "bcdock", "al-vsix", version)
}

func downloadFile(ctx context.Context, url, dest string, insecure bool, timeout time.Duration) error {
	tr := &http.Transport{}
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // gated by --insecure
	}
	client := &http.Client{Transport: tr, Timeout: timeout}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("GET %s: %d %s", url, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

func extractZip(src, destDir string) error {
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	for _, f := range r.File {
		// Reject path-traversal entries that would write outside destDir.
		path := filepath.Join(destDir, f.Name)
		if !strings.HasPrefix(path, filepath.Clean(destDir)+string(os.PathSeparator)) && path != filepath.Clean(destDir) {
			return fmt.Errorf("zip entry escapes destination: %s", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		w, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			_ = w.Close()
			return err
		}
		if _, err := io.Copy(w, rc); err != nil { //nolint:gosec // file size bounded by zip entry; CLI-only context
			_ = w.Close()
			_ = rc.Close()
			return err
		}
		_ = rc.Close()
		_ = w.Close()
	}
	return nil
}

func init() {
	alCompileCmd.Flags().String("env", "", "Env whose BC platform's alc to use (required)")
	alCompileCmd.Flags().String("project", ".", "AL project directory passed to alc as /project:")
	alCompileCmd.Flags().String("package-cache", ".alpackages", "Symbol cache directory passed as /packagecachepath:")
	alCompileCmd.Flags().String("out", "", "Output .app file passed as /out: (alc derives the default from app.json if empty)")
	alCompileCmd.Flags().Bool("refresh", false, "Re-download the vsix even if the cached copy exists")
	alCompileCmd.Flags().Bool("insecure", false, "Skip TLS verification for the downloads endpoint (self-signed certs)")
	alCompileCmd.Flags().StringSlice("cop", nil, "Code cop to run: CodeCop, AppSourceCop, PerTenantExtensionCop or UICop (repeatable)")
	alCompileCmd.Flags().Duration("timeout", 5*time.Minute, "vsix download timeout")

	alCmd.AddCommand(alCompileCmd)
	RootCmd.AddCommand(alCmd)
}
