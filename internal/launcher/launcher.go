package launcher

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/aBITnav/csql/internal/instance"
)

// Target defines parameters for launching an interactive CLI or GUI database client
// against an active local csql tunnel.
type Target struct {
	Engine   instance.Engine
	Host     string
	Port     int
	User     string
	Password string
	Database string
	IAMAuth  bool
	Client   string // optional explicit CLI: psql, pgcli, mysql, mycli, sqlcmd
	Extra    []string
}

// CommandSpec is a deterministic, shell-injection-free exec specification.
type CommandSpec struct {
	Binary string
	Args   []string
	Env    map[string]string
}

// BuildCLISpec builds the exact binary, argument slice, and environment variables
// for launching a native interactive database shell over the local tunnel.
func BuildCLISpec(t Target) (CommandSpec, error) {
	host := t.Host
	if host == "" {
		host = "127.0.0.1"
	}
	portStr := strconv.Itoa(t.Port)
	client := strings.ToLower(strings.TrimSpace(t.Client))

	if client == "" {
		switch t.Engine {
		case instance.EnginePostgres:
			client = "psql"
		case instance.EngineMySQL:
			client = "mysql"
		case instance.EngineSQLServer:
			client = "sqlcmd"
		default:
			return CommandSpec{}, fmt.Errorf("cannot infer default CLI client for engine %q; pass --client", t.Engine)
		}
	}

	env := instance.BuildChildEnv(t.Engine, host, t.Port, t.User, t.Password, t.Database)
	var args []string

	switch client {
	case "psql", "pgcli":
		args = append(args, "-h", host, "-p", portStr)
		if t.User != "" {
			args = append(args, "-U", t.User)
		}
		db := t.Database
		if db == "" {
			db = "postgres"
		}
		args = append(args, "-d", db)
	case "mysql", "mycli":
		args = append(args, "--protocol=TCP", "-h", host, "-P", portStr)
		if t.User != "" {
			args = append(args, "-u", t.User)
		}
		if t.IAMAuth {
			// MySQL IAM auth injects the OAuth2 token in the connector handshake;
			// passing --enable-cleartext-plugin avoids interactive auth prompts.
			args = append(args, "--enable-cleartext-plugin")
		}
		if t.Database != "" {
			args = append(args, t.Database)
		}
	case "sqlcmd":
		args = append(args, "-S", fmt.Sprintf("%s,%s", host, portStr))
		if t.User != "" {
			args = append(args, "-U", t.User)
		}
		if t.Database != "" {
			args = append(args, "-d", t.Database)
		}
	default:
		return CommandSpec{}, fmt.Errorf("unsupported CLI client %q (supported: psql, pgcli, mysql, mycli, sqlcmd)", client)
	}

	args = append(args, t.Extra...)
	return CommandSpec{
		Binary: client,
		Args:   args,
		Env:    env,
	}, nil
}

// ExecCLI executes the interactive CLI command attached to stdin/stdout/stderr.
func ExecCLI(ctx context.Context, spec CommandSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	binPath, err := exec.LookPath(spec.Binary)
	if err != nil {
		return 1, fmt.Errorf("database client %q not found in PATH: %w", spec.Binary, err)
	}

	cmd := exec.CommandContext(ctx, binPath, spec.Args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Env = MergeEnv(os.Environ(), spec.Env)

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errorsAs(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 1, err
	}
	return 0, nil
}

// GUITool enumerates supported desktop database GUIs.
type GUITool string

const (
	GUITablePlus GUITool = "tableplus"
	GUIDBeaver   GUITool = "dbeaver"
	GUIDataGrip  GUITool = "datagrip"
	GUIVSCode    GUITool = "vscode"
)

// GUIInstruction holds the launch command and copyable connection URI for a GUI client.
type GUIInstruction struct {
	Tool          GUITool `json:"tool"`
	ConnectionURI string  `json:"connectionUri"`
	Command       string  `json:"command"`
	Args          []string `json:"args"`
	Notes         string  `json:"notes"`
}

// BuildGUIInstruction computes the native OS launch invocation or deep-link URI for a desktop GUI.
func BuildGUIInstruction(tool GUITool, t Target, goos string) (GUIInstruction, error) {
	if goos == "" {
		goos = runtime.GOOS
	}
	uri := instance.BuildDatabaseURL(t.Engine, t.Host, t.Port, t.User, t.Password, t.Database)
	opener := "xdg-open"
	if goos == "darwin" {
		opener = "open"
	} else if goos == "windows" {
		opener = "cmd"
	}

	switch GUITool(strings.ToLower(strings.TrimSpace(string(tool)))) {
	case GUITablePlus:
		args := []string{uri}
		if goos == "windows" {
			args = []string{"/c", "start", "", uri}
		}
		return GUIInstruction{
			Tool:          GUITablePlus,
			ConnectionURI: uri,
			Command:       opener,
			Args:          args,
			Notes:         "TablePlus natively opens postgresql:// and mysql:// deep links. Keep this csql session running while connected.",
		}, nil
	case GUIDBeaver:
		driver := "postgresql"
		if t.Engine == instance.EngineMySQL {
			driver = "mysql8"
		} else if t.Engine == instance.EngineSQLServer {
			driver = "microsoft"
		}
		conParam := fmt.Sprintf("driver=%s|host=%s|port=%d|database=%s|user=%s|save=false",
			driver, fallbackHost(t.Host), t.Port, t.Database, t.User)
		bin := "dbeaver"
		args := []string{"-con", conParam}
		if goos == "darwin" {
			bin = "open"
			args = []string{"-a", "DBeaver", "--args", "-con", conParam}
		}
		return GUIInstruction{
			Tool:          GUIDBeaver,
			ConnectionURI: uri,
			Command:       bin,
			Args:          args,
			Notes:         "Launches DBeaver with an ephemeral non-saved connection pointing to the active csql tunnel.",
		}, nil
	case GUIDataGrip:
		bin := "datagrip"
		args := []string{}
		if goos == "darwin" {
			bin = "open"
			args = []string{"-a", "DataGrip"}
		}
		return GUIInstruction{
			Tool:          GUIDataGrip,
			ConnectionURI: uri,
			Command:       bin,
			Args:          args,
			Notes:         fmt.Sprintf("In DataGrip, choose New -> Data Source from URL and paste: %s", uri),
		}, nil
	case GUIVSCode:
		return GUIInstruction{
			Tool:          GUIVSCode,
			ConnectionURI: uri,
			Command:       "code",
			Args:          []string{"."},
			Notes:         fmt.Sprintf("Connect your VS Code PostgreSQL/MySQL extension to %s:%d (URI: %s)", fallbackHost(t.Host), t.Port, uri),
		}, nil
	default:
		return GUIInstruction{}, fmt.Errorf("unsupported GUI %q (supported: tableplus, dbeaver, datagrip, vscode)", tool)
	}
}

// MergeEnv overlays key-value overrides onto a base os.Environ() slice without duplicates.
func MergeEnv(base []string, overrides map[string]string) []string {
	merged := make(map[string]string, len(base)+len(overrides))
	order := make([]string, 0, len(base)+len(overrides))

	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, exists := merged[k]; !exists {
			order = append(order, k)
		}
		merged[k] = v
	}
	for k, v := range overrides {
		if _, exists := merged[k]; !exists {
			order = append(order, k)
		}
		merged[k] = v
	}

	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func fallbackHost(h string) string {
	if h == "" {
		return "127.0.0.1"
	}
	return h
}

func errorsAs(err error, target **exec.ExitError) bool {
	if err == nil {
		return false
	}
	e, ok := err.(*exec.ExitError)
	if ok {
		*target = e
	}
	return ok
}
