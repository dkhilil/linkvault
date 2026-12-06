// Package zodtest checks Go schemas against the zod schemas they copy, by
// running the real ones in Node. Tests use it so that every message and
// parsed value stays the same as in the Next.js API.
package zodtest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// Case is a zod schema, given as a JavaScript expression with z (zod) and S
// (the exports of packages/lib/schemaValidation.ts) in scope, the Go schema
// copying it, and JSON inputs to try on both. Env is set in process.env
// before the expression runs, for schemas that read it.
type Case struct {
	JS     string
	Go     validate.Schema
	Env    map[string]string
	Inputs []string
}

type result struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Data    any    `json:"data"`
	Error   string `json:"error"`
}

const script = `
import { createRequire } from "node:module";
import { pathToFileURL } from "node:url";
const root = process.argv[2];
const require = createRequire(root + "/package.json");
const { z } = await import(pathToFileURL(require.resolve("zod")).href);
const S = await import(pathToFileURL(root + "/packages/lib/schemaValidation.ts").href);
let input = "";
for await (const chunk of process.stdin) input += chunk;
const out = [];
for (const c of JSON.parse(input)) {
  const saved = { ...process.env };
  Object.assign(process.env, c.env ?? {});
  let schema;
  try {
    schema = new Function("z", "S", "return (" + c.js + ");")(z, S);
  } catch (e) {
    out.push(c.inputs.map(() => ({ error: String(e) })));
    continue;
  } finally {
    for (const k of Object.keys(process.env)) if (!(k in saved)) delete process.env[k];
    Object.assign(process.env, saved);
  }
  out.push(c.inputs.map((raw) => {
    const r = schema.safeParse(JSON.parse(raw));
    if (r.success) return { ok: true, data: r.data };
    const issue = r.error.issues[0];
    return { ok: false, message: "Error: " + issue.message + " [" + issue.path.join(", ") + "]" };
  }));
}
process.stdout.write(JSON.stringify(out));
`

// Compare runs every case in zod and in Go and reports each difference. It
// skips when Node or the workspace's dependencies aren't there, except on CI.
func Compare(t *testing.T, cases ...Case) {
	t.Helper()
	root, tsx := workspace(t)

	dir := t.TempDir()
	file := filepath.Join(dir, "zod.mts")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}

	type jsCase struct {
		JS     string            `json:"js"`
		Env    map[string]string `json:"env,omitempty"`
		Inputs []string          `json:"inputs"`
	}
	payload := make([]jsCase, len(cases))
	for i, c := range cases {
		payload[i] = jsCase{JS: c.JS, Env: c.Env, Inputs: c.Inputs}
	}
	stdin, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(tsx, file, root)
	cmd.Dir = root
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("running zod: %v\n%s", err, stderr.String())
	}
	var results [][]result
	if err := json.Unmarshal(stdout, &results); err != nil {
		t.Fatalf("reading zod's results: %v\n%s", err, stdout)
	}

	for i, c := range cases {
		for j, raw := range c.Inputs {
			want := results[i][j]
			if want.Error != "" {
				t.Errorf("%s: %s", c.JS, want.Error)
				continue
			}
			got, message := validate.Parse(c.Go, decode(t, raw))
			switch {
			case !want.OK && message != want.Message:
				t.Errorf("%s on %s:\n go  %q\n zod %q", c.JS, raw, message, want.Message)
			case want.OK && message != "":
				t.Errorf("%s on %s: go says %q, zod accepts it", c.JS, raw, message)
			case want.OK && !reflect.DeepEqual(normalize(t, got), normalize(t, want.Data)):
				t.Errorf("%s on %s:\n go  %v\n zod %v", c.JS, raw, normalize(t, got), normalize(t, want.Data))
			}
		}
	}
}

// workspace finds the repository root above the working directory and its
// tsx binary.
func workspace(t *testing.T) (root, tsx string) {
	t.Helper()
	unavailable := func(reason string) {
		if os.Getenv("CI") != "" {
			t.Fatalf("zod comparison unavailable on CI: %s", reason)
		}
		t.Skipf("zod comparison skipped: %s", reason)
	}

	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "packages", "lib", "schemaValidation.ts")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			unavailable("no packages/lib/schemaValidation.ts above " + dir)
		}
		dir = parent
	}
	tsx = filepath.Join(dir, "node_modules", ".bin", "tsx")
	if _, err := os.Stat(tsx); err != nil {
		unavailable("no " + tsx + " (yarn install)")
	}
	if _, err := exec.LookPath("node"); err != nil {
		unavailable("no node")
	}
	return dir, tsx
}

func decode(t *testing.T, raw string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("input %s: %v", raw, err)
	}
	return v
}

// normalize turns a parsed value into what JSON.stringify would make of it.
func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
