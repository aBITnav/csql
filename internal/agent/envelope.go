package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// Standard machine-readable error codes emitted under `--agent` mode so coding agents
// can branch deterministically and self-heal without parsing prose.
const (
	ErrCodeGeneric          = "CSQL_ERR_GENERIC"
	ErrCodeAuthMissing      = "CSQL_ERR_ADC_MISSING"
	ErrCodeIAMFlagOff       = "CSQL_ERR_IAM_FLAG_OFF"
	ErrCodePermissionDenied = "CSQL_ERR_PERMISSION_DENIED"
	ErrCodeBackupStale      = "CSQL_ERR_BACKUP_POLICY_FAILED"
	ErrCodeOpInProgress     = "CSQL_ERR_OP_IN_PROGRESS"
	ErrCodeLockUnsafe       = "CSQL_ERR_MIGRATION_LOCK_UNSAFE"
	ErrCodeDoctorFailed     = "CSQL_ERR_DOCTOR_FAILED"
	ErrCodeInvalidArgs      = "CSQL_ERR_INVALID_ARGS"
	ErrCodeCostExceeded     = "CSQL_ERR_QUERY_COST_EXCEEDED"
)

// Envelope is the deterministic JSON wrapper printed in `--agent` mode.
type Envelope struct {
	OK           bool     `json:"ok"`
	Command      string   `json:"command,omitempty"`
	ErrorCode    string   `json:"errorCode,omitempty"`
	Message      string   `json:"message,omitempty"`
	Retryable    bool     `json:"retryable,omitempty"`
	NextCommands []string `json:"nextCommands,omitempty"`
	Data         any      `json:"data,omitempty"`
	Truncated    bool     `json:"truncated,omitempty"`
}

// ClassifyError maps a Go error into a structured Envelope with machine-actionable nextCommands.
func ClassifyError(cmdName string, exitCode int, err error) Envelope {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	lower := strings.ToLower(msg)

	env := Envelope{
		OK:        false,
		Command:   cmdName,
		ErrorCode: ErrCodeGeneric,
		Message:   msg,
	}

	switch {
	case exitCode == 2 || strings.Contains(lower, "backup safety policy") || strings.Contains(lower, "backup guard"):
		env.ErrorCode = ErrCodeBackupStale
		env.NextCommands = []string{
			"csql backup status --agent",
			"csql run --take-backup -- <migration-cmd>",
		}
	case exitCode == 3 || strings.Contains(lower, "doctor"):
		env.ErrorCode = ErrCodeDoctorFailed
		env.NextCommands = []string{"csql doctor --agent"}
	case strings.Contains(lower, "application default credentials") || strings.Contains(lower, "token"):
		env.ErrorCode = ErrCodeAuthMissing
		env.NextCommands = []string{"gcloud auth application-default login"}
	case strings.Contains(lower, "iam_authentication"):
		env.ErrorCode = ErrCodeIAMFlagOff
		env.NextCommands = []string{"gcloud sql instances patch <instance> --database-flags=cloudsql.iam_authentication=on"}
	case strings.Contains(lower, "permission denied") || strings.Contains(lower, "403") || strings.Contains(lower, "forbidden"):
		env.ErrorCode = ErrCodePermissionDenied
		env.NextCommands = []string{"csql iam check -i <instance> --member <principal>"}
	case strings.Contains(lower, "operation") && strings.Contains(lower, "progress"):
		env.ErrorCode = ErrCodeOpInProgress
		env.Retryable = true
		env.NextCommands = []string{"csql ops -i <instance> --agent"}
	case exitCode == 4 || (strings.Contains(lower, "lock") && strings.Contains(lower, "migration")) || strings.Contains(lower, "migration lint failed"):
		env.ErrorCode = ErrCodeLockUnsafe
		env.NextCommands = []string{"csql lint-migration <file.sql> --agent"}
	case strings.Contains(lower, "invalid") || strings.Contains(lower, "required"):
		env.ErrorCode = ErrCodeInvalidArgs
	}

	return env
}

// WriteEnvelope writes a compact JSON envelope, optionally clamping Data to maxTokens (~4 chars/token).
func WriteEnvelope(w io.Writer, env Envelope, maxTokens int) error {
	marshalCompact := func(v any) ([]byte, error) {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return nil, err
		}
		return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
	}

	raw, err := marshalCompact(env)
	if err != nil {
		return err
	}
	if maxTokens > 0 {
		maxBytes := maxTokens * 4
		if len(raw) > maxBytes {
			// Replace Data with a compact truncated preview string so valid JSON is guaranteed.
			preview := string(raw)
			if len(preview) > maxBytes-180 && maxBytes > 220 {
				preview = preview[:maxBytes-180]
			}
			env.Truncated = true
			env.Data = map[string]any{
				"note":    "Output exceeded --max-tokens budget; narrow query with --tables, --limit, or higher --max-tokens",
				"preview": preview,
			}
			raw, err = marshalCompact(env)
			if err != nil {
				return err
			}
		}
	}
	_, err = w.Write(append(raw, '\n'))
	return err
}
