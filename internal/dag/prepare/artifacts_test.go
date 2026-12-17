package prepare

import (
	"crypto/md5"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func writeTestFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write test file failed: %v", err)
	}
	return path
}

func md5Hex(parts ...string) string {
	hasher := md5.New()
	for _, part := range parts {
		hasher.Write([]byte(part))
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

func TestArtifactsDigests(t *testing.T) {
	dir := t.TempDir()
	mainFile := writeTestFile(t, dir, "main.sh", "echo main\n")
	ioSchemaFile := writeTestFile(t, dir, "io_schema.json", `{"inputs":[]}`)

	artifacts := &Artifacts{
		RunScript:    []byte("#!/usr/bin/env bash\nrun\n"),
		ParamsJSON:   []byte("{\n  \"a\": 1\n}\n"),
		MainFile:     mainFile,
		IOSchemaFile: ioSchemaFile,
	}

	digests, err := artifacts.Digests()
	if err != nil {
		t.Fatalf("Digests failed: %v", err)
	}
	if want := md5Hex("echo main\n"); digests.ScriptMD5 != want {
		t.Fatalf("unexpected script md5: got=%s want=%s", digests.ScriptMD5, want)
	}
	if want := md5Hex(string(artifacts.ParamsJSON)); digests.ParamsMD5 != want {
		t.Fatalf("unexpected params md5: got=%s want=%s", digests.ParamsMD5, want)
	}
	if want := md5Hex(`{"inputs":[]}`); digests.IOSchemaMD5 != want {
		t.Fatalf("unexpected io_schema md5: got=%s want=%s", digests.IOSchemaMD5, want)
	}
}

func TestArtifactsDigestsSkipsMissingIOSchema(t *testing.T) {
	dir := t.TempDir()
	mainFile := writeTestFile(t, dir, "main.sh", "echo main\n")

	artifacts := &Artifacts{
		RunScript:    []byte("run\n"),
		ParamsJSON:   []byte("{}\n"),
		MainFile:     mainFile,
		IOSchemaFile: filepath.Join(dir, "missing_io_schema.json"),
	}

	digests, err := artifacts.Digests()
	if err != nil {
		t.Fatalf("Digests failed: %v", err)
	}
	if want := md5Hex("{}\n"); digests.ParamsMD5 != want {
		t.Fatalf("unexpected params md5: got=%s want=%s", digests.ParamsMD5, want)
	}
	if digests.IOSchemaMD5 != "" {
		t.Fatalf("missing io_schema must have an empty md5, got %q", digests.IOSchemaMD5)
	}
}

func TestArtifactsDigestsRequiresMainFile(t *testing.T) {
	artifacts := &Artifacts{
		RunScript:  []byte("run\n"),
		ParamsJSON: []byte("{}\n"),
		MainFile:   "",
	}
	if _, err := artifacts.Digests(); err == nil {
		t.Fatal("expected error when MainFile is empty")
	}
}
