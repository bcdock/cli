package cli

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The BC 29 extension: its real bin listing and the compiler's real runtime config.

//go:embed testdata/al-vsix-29-bin.txt
var flatVsixListing string

//go:embed testdata/alc-29.runtimeconfig.json
var flatRuntimeConfig string

const (
	core10 = "Microsoft.NETCore.App 10.0.15 [/x]"
	core8  = "Microsoft.NETCore.App 8.0.11 [/x]"
	core9  = "Microsoft.NETCore.App 9.0.20 [/x]"
	core11 = "Microsoft.NETCore.App 11.0.0 [/x]"
	asp10  = "Microsoft.AspNetCore.App 10.0.15 [/x]"
)

func makeFlatVsix(t *testing.T, runtimeConfig string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range strings.Split(strings.TrimSpace(flatVsixListing), "\n") {
		if strings.HasPrefix(name, "#") {
			continue
		}
		body := "fake"
		if name == "extension/bin/alc.runtimeconfig.json" {
			body = runtimeConfig
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// withDotnet makes PATH hold only a fake dotnet that lists the given runtimes and
// echoes any other call. With no runtimes, PATH holds no dotnet at all.
func withDotnet(t *testing.T, runtimes ...string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake dotnet is a shell script")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("DOTNET_ROLL_FORWARD", "")
	if len(runtimes) == 0 {
		return
	}
	script := "#!/bin/sh\nif [ \"$1\" = \"--list-runtimes\" ]; then\n"
	for _, r := range runtimes {
		script += "  echo '" + r + "'\n"
	}
	script += "  exit 0\nfi\necho \"FAKE_DOTNET roll=[$DOTNET_ROLL_FORWARD] $@\"\nexit ${FAKE_ALC_EXIT:-0}\n"
	if err := os.WriteFile(filepath.Join(bin, "dotnet"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func compile(t *testing.T, apiURL string, extra ...string) (string, error) {
	t.Helper()
	stdout, _, err := RunCmd(t, append([]string{"--api-url", apiURL, "--token", "bdk_test",
		"al", "compile", "--env", alEnvID, "--out", "/tmp/o.app"}, extra...)...)
	return stdout, err
}

func flatBin(cacheDir string) string {
	return filepath.Join(cacheDir, "27.1.41698.0", "extension", "bin")
}

func TestALCompile_FlatLayout_RunsAlcDllThroughDotnetAndReusesTheCache(t *testing.T) {
	withDotnet(t, core8, core10) // no ASP.NET Core: alc does not need it
	cacheDir := withAlCacheDir(t)
	apiURL, calls := alHarness(t, makeFlatVsix(t, flatRuntimeConfig))

	want := "FAKE_DOTNET roll=[] " + filepath.Join(flatBin(cacheDir), "alc.dll") +
		" /project:. /packagecachepath:.alpackages /out:/tmp/o.app /generatecode+\n"
	for run := 1; run <= 2; run++ {
		stdout, err := compile(t, apiURL, "--", "/generatecode+")
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if !strings.Contains(stdout, want) {
			t.Errorf("run %d: want %q, got: %s", run, want, stdout)
		}
	}
	if *calls != 1 {
		t.Errorf("want 1 vsix download over two compiles, got %d", *calls)
	}
}

func TestALCompile_FlatLayout_CopsSitBesideTheCompiler(t *testing.T) {
	withDotnet(t, core10)
	cacheDir := withAlCacheDir(t)
	apiURL, _ := alHarness(t, makeFlatVsix(t, flatRuntimeConfig))
	stdout, err := compile(t, apiURL, "--cop", "CodeCop,AppSourceCop,PerTenantExtensionCop,UICop")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, n := range []string{"Analyzers.Common", "CodeCop", "AppSourceCop", "PerTenantExtensionCop", "UICop"} {
		want = append(want, "/analyzer:"+filepath.Join(flatBin(cacheDir), "Microsoft.Dynamics.Nav."+n+".dll"))
	}
	if !strings.Contains(stdout, strings.Join(want, " ")) {
		t.Errorf("want %s\ngot %s", strings.Join(want, " "), stdout)
	}
}

func TestALCompile_FlatLayout_RefusesWithoutASuitableRuntime(t *testing.T) {
	for name, tc := range map[string]struct {
		runtimes []string
		want     string
	}{
		"no dotnet":         {nil, "'dotnet' was not found"},
		"too old":           {[]string{core8, core9}, "only .NET 8, 9 was found"},
		"only ASP.NET Core": {[]string{asp10}, "no .NET runtime was found"},
	} {
		t.Run(name, func(t *testing.T) {
			withDotnet(t, tc.runtimes...)
			withAlCacheDir(t)
			apiURL, _ := alHarness(t, makeFlatVsix(t, flatRuntimeConfig))
			stdout, err := compile(t, apiURL)
			if err == nil {
				t.Fatal("want a refusal")
			}
			for _, w := range []string{tc.want, "BC 27.1.41698.0", ".NET 10 runtime", "https://dotnet.microsoft.com/download/dotnet/10.0"} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("want %q in: %v", w, err)
				}
			}
			if strings.Contains(stdout, "FAKE_DOTNET") {
				t.Errorf("the compiler ran anyway: %s", stdout)
			}
		})
	}
}

func TestALCompile_FlatLayout_RollsForwardWhenOnlyANewerRuntimeIsInstalled(t *testing.T) {
	withDotnet(t, core11)
	withAlCacheDir(t)
	apiURL, _ := alHarness(t, makeFlatVsix(t, flatRuntimeConfig))
	stdout, err := compile(t, apiURL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "FAKE_DOTNET roll=[Major] ") {
		t.Errorf("want DOTNET_ROLL_FORWARD=Major, got: %s", stdout)
	}
}

func TestALCompile_FlatLayout_RequiredMajorComesFromTheExtension(t *testing.T) {
	withDotnet(t, core10)
	withAlCacheDir(t)
	apiURL, _ := alHarness(t, makeFlatVsix(t, strings.ReplaceAll(flatRuntimeConfig, "10.0", "12.0")))
	_, err := compile(t, apiURL)
	if err == nil || !strings.Contains(err.Error(), ".NET 12 runtime, and only .NET 10 was found") {
		t.Fatalf("want a .NET 12 requirement, got: %v", err)
	}
}

func TestALCompile_OldLayout_NeedsNoDotnet(t *testing.T) {
	withDotnet(t) // nothing on PATH
	withAlCacheDir(t)
	apiURL, _ := alHarness(t, makeFakeVsix(t))
	stdout, err := compile(t, apiURL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "FAKE_ALC /project:. ") {
		t.Errorf("want the native alc to run, got: %s", stdout)
	}
}

func TestALCompile_FlatLayout_CompilerExitCodePassesThrough(t *testing.T) {
	withDotnet(t, core10)
	t.Setenv("FAKE_ALC_EXIT", "3")
	withAlCacheDir(t)
	apiURL, _ := alHarness(t, makeFlatVsix(t, flatRuntimeConfig))
	_, err := compile(t, apiURL)
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Fatalf("want the compiler's exit error (3), got: %v", err)
	}
}

func TestALCompile_NeitherLayout_KeepsTheNotFoundError(t *testing.T) {
	withDotnet(t, core10)
	withAlCacheDir(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, _ = zw.Create("extension/package.json")
	_ = zw.Close()
	apiURL, _ := alHarness(t, buf.Bytes())
	_, err := compile(t, apiURL)
	if err == nil || !strings.Contains(err.Error(), "after extraction (vsix layout changed?)") {
		t.Fatalf("want today's not-found error, got: %v", err)
	}
}
