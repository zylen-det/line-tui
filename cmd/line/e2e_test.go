package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildLineBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "line")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build binary: %v\n%s", err, out)
	}
	return bin
}

func runBinary(t *testing.T, bin string, env []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("exec %v: %v", args, err)
		}
		code = exitErr.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func TestBinaryCLIE2E(t *testing.T) {
	bin := buildLineBinary(t)

	for _, tc := range []struct {
		name    string
		args    []string
		wantOut string
	}{
		{"root", nil, "Read and send LINE messages"},
		{"help", []string{"help", "send"}, "Usage:"},
		{"version", []string{"version"}, "line "},
		{"completion", []string{"completion", "bash"}, "_line_completion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, code := runBinary(t, bin, nil, tc.args...)
			if code != 0 || errOut != "" || !strings.Contains(out, tc.wantOut) {
				t.Fatalf("args=%v code=%d err=%q out=%q", tc.args, code, errOut, out)
			}
		})
	}

	t.Run("error_format_json_and_read_only", func(t *testing.T) {
		for _, tc := range []struct {
			args []string
			env  []string
		}{
			{args: []string{"--error-format", "json", "unknown-cmd"}},
			{args: []string{"--error-format", "json", "--read-only", "send", "id:u-alice", "--text", "hi"}},
			{args: []string{"--error-format", "json", "react", "id:u-alice", "--message", "1", "--reaction", "love"}, env: []string{"LINE_CLI_READ_ONLY=1"}},
		} {
			out, errOut, code := runBinary(t, bin, tc.env, tc.args...)
			if code != 1 || out != "" {
				t.Fatalf("args=%v code=%d out=%q err=%q", tc.args, code, out, errOut)
			}
			var payload struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(errOut), &payload); err != nil {
				t.Fatalf("invalid json error %q: %v", errOut, err)
			}
			if payload.Error.Code == "" || payload.Error.Message == "" {
				t.Fatalf("missing error fields in %q", errOut)
			}
		}
	})
}
