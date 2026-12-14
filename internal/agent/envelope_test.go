package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestClassifyErrorCodesAndNextCommands(t *testing.T) {
	cases := []struct {
		name      string
		exitCode  int
		err       error
		wantCode  string
		retryable bool
	}{
		{"backup guard exit 2", 2, errors.New("backup safety policy failed"), ErrCodeBackupStale, false},
		{"doctor exit 3", 3, errors.New("doctor found failures"), ErrCodeDoctorFailed, false},
		{"lint exit 4", 4, errors.New("migration lint failed"), ErrCodeLockUnsafe, false},
		{"adc missing", 1, errors.New("could not find Application Default Credentials"), ErrCodeAuthMissing, false},
		{"iam flag off", 1, errors.New("cloudsql.iam_authentication is off"), ErrCodeIAMFlagOff, false},
		{"403 permission", 1, errors.New("googleapi: Error 403: forbidden"), ErrCodePermissionDenied, false},
		{"op in progress", 1, errors.New("operation op-123 is already in progress"), ErrCodeOpInProgress, true},
		{"invalid args", 1, errors.New("instance required"), ErrCodeInvalidArgs, false},
		{"generic", 1, errors.New("unexpected network reset"), ErrCodeGeneric, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := ClassifyError("test-cmd", tc.exitCode, tc.err)
			if env.OK {
				t.Fatal("expected OK=false")
			}
			if env.ErrorCode != tc.wantCode {
				t.Fatalf("got ErrorCode=%q, want %q", env.ErrorCode, tc.wantCode)
			}
			if env.Retryable != tc.retryable {
				t.Fatalf("got Retryable=%v, want %v", env.Retryable, tc.retryable)
			}
		})
	}
}

func TestWriteEnvelopeAndMaxTokensTruncation(t *testing.T) {
	var buf bytes.Buffer
	err := WriteEnvelope(&buf, Envelope{
		OK:      true,
		Command: "context",
		Data:    map[string]string{"payload": strings.Repeat("x", 4000)},
	}, 100)
	if err != nil {
		t.Fatalf("WriteEnvelope failed: %v", err)
	}

	var decoded Envelope
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("truncated output must remain valid JSON: %v\nraw=%s", err, buf.String())
	}
	if !decoded.Truncated || !decoded.OK {
		t.Fatalf("expected OK=true and Truncated=true, got %+v", decoded)
	}
}
