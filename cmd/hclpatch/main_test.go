package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIApplyDiffCheckInPlace(t *testing.T) {
	dir := t.TempDir()
	patchFile := filepath.Join(dir, "bump.hclpatch")
	targetFile := filepath.Join(dir, "main.tf")

	patchSrc := `
param "env" { type = string }
param "replicas" { type = number }

select "resource" "aws_instance" "web" {
  set "instance_type" { value = "t3.${param.env}" }
  set "count"         { value = param.replicas }
}
`
	targetSrc := `resource "aws_instance" "web" {
  ami           = "ami-123"
  instance_type = "t3.micro"
}
`
	if err := os.WriteFile(patchFile, []byte(patchSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetFile, []byte(targetSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. -check returns exit code 2 when changes are needed.
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"-patch", patchFile,
		"-target", targetFile,
		"-param", "env=large",
		"-param", "replicas=3",
		"-check", "-diff",
	}, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("expected exit code 2, got %d (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `-  instance_type = "t3.micro"`) ||
		!strings.Contains(stdout.String(), `+  instance_type = "t3.large"`) {
		t.Fatalf("unexpected diff:\n%s", stdout.String())
	}

	// 2. -in-place writes patched file using -params-json.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"-patch", patchFile,
		"-target", targetFile,
		"-params-json", `{"env":"large","replicas":3}`,
		"-in-place",
	}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d (stderr: %s)", code, stderr.String())
	}

	// 3. Re-running -check now returns 0 (idempotent!).
	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"-patch", patchFile,
		"-target", targetFile,
		"-param", "env=large",
		"-param", "replicas=3",
		"-check",
	}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on idempotent re-check, got %d (stderr: %s)", code, stderr.String())
	}

	// 4. Stdin/stdout mode works when -target is omitted.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"-patch", patchFile,
		"-param", "env=medium",
		"-param", "replicas=2",
	}, strings.NewReader(targetSrc), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("stdin mode failed: code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `instance_type = "t3.medium"`) ||
		!strings.Contains(stdout.String(), `count         = 2`) {
		t.Fatalf("unexpected stdin output:\n%s", stdout.String())
	}
}
