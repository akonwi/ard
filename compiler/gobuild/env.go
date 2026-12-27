package gobuild

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/akonwi/ard/compiler/toolchain"
)

// goEnv is the go command's configuration for a build, as `go env` reports
// it: the environment combined with the user's go env file and the
// toolchain's defaults.
type goEnv struct {
	GOVERSION    string
	GOOS         string
	GOARCH       string
	GOFLAGS      string
	GOEXPERIMENT string
	CgoEnabled   string `json:"CGO_ENABLED"`
	CC           string
	CXX          string
	CgoCFLAGS    string `json:"CGO_CFLAGS"`
	CgoCPPFLAGS  string `json:"CGO_CPPFLAGS"`
	CgoCXXFLAGS  string `json:"CGO_CXXFLAGS"`
	CgoLDFLAGS   string `json:"CGO_LDFLAGS"`
	GO386        string
	GOAMD64      string
	GOARM        string
	GOARM64      string
	GOMIPS       string
	GOMIPS64     string
	GOPPC64      string
	GORISCV64    string
	GOWASM       string
}

var goEnvNames = []string{
	"GOVERSION", "GOOS", "GOARCH", "GOFLAGS", "GOEXPERIMENT",
	"CGO_ENABLED", "CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS",
	"GO386", "GOAMD64", "GOARM", "GOARM64", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64", "GOWASM",
}

func readGoEnv(ctx context.Context, tc toolchain.Toolchain, dir string, env []string) (goEnv, error) {
	cmd := tc.Command(dir, env, append([]string{"env", "-json"}, goEnvNames...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := runContext(ctx, cmd)
	if err != nil {
		return goEnv{}, fmt.Errorf("go env: %v\n%s", err, stderr.Bytes())
	}
	var parsed goEnv
	if err := json.Unmarshal(out, &parsed); err != nil {
		return goEnv{}, fmt.Errorf("go env: %v", err)
	}
	return parsed, nil
}

// archSetting is the GOARCH-specific variable the go command records and
// passes to its tools (cmd/go/internal/cfg.GetArchEnv).
func (e goEnv) archSetting() (string, string) {
	switch e.GOARCH {
	case "386":
		return "GO386", e.GO386
	case "amd64":
		return "GOAMD64", e.GOAMD64
	case "arm":
		return "GOARM", e.GOARM
	case "arm64":
		return "GOARM64", e.GOARM64
	case "mips", "mipsle":
		return "GOMIPS", e.GOMIPS
	case "mips64", "mips64le":
		return "GOMIPS64", e.GOMIPS64
	case "ppc64", "ppc64le":
		return "GOPPC64", e.GOPPC64
	case "riscv64":
		return "GORISCV64", e.GORISCV64
	case "wasm":
		return "GOWASM", e.GOWASM
	}
	return "", ""
}

// toolEnv is the environment for compile and link: the go command's
// environment with the target settings it resolved, which may come from the
// user's go env file rather than the process environment.
func (e goEnv) toolEnv(tc toolchain.Toolchain, base []string) []string {
	env := append(tc.Env(base), "GOOS="+e.GOOS, "GOARCH="+e.GOARCH, "GOEXPERIMENT="+e.GOEXPERIMENT)
	if key, value := e.archSetting(); key != "" {
		env = append(env, key+"="+value)
	}
	return env
}
