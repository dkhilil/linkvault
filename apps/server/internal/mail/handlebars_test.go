package mail

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
)

// repoRoot is the root of the repository, which holds the handlebars package
// the Next.js app filled the templates with.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func templatesDir(t *testing.T) string {
	return filepath.Join(repoRoot(t), "apps/server/templates")
}

// handlebars fills the template with the real Handlebars, for comparing the
// Go rendering with.
func handlebars(t *testing.T, template string, data map[string]string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	root := repoRoot(t)
	input, _ := json.Marshal(data)
	cmd := exec.Command(node, "-e", `
const { createRequire } = require("node:module");
const fs = require("node:fs");
const req = createRequire(process.argv[1] + "/package.json");
const Handlebars = req("handlebars");
const template = fs.readFileSync(process.argv[2], "utf8");
process.stdout.write(Handlebars.compile(template)(JSON.parse(process.argv[3])));
`, root, filepath.Join(templatesDir(t), template), string(input))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("handlebars: %v %s", err, stderr.String())
	}
	return string(out)
}

// Characters Handlebars escapes, to check the Go rendering escapes the same.
const awkward = `Jane "J" <O'Neil> & co` + "` = ok"
