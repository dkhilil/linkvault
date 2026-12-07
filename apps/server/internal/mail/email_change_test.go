package mail

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
)

// The template is shared with the Next.js app's Handlebars, so the Go
// rendering must give the same HTML.
func TestRenderEmailChangeLikeHandlebars(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	templates := filepath.Join(root, "apps/web/templates")
	data := EmailChange{
		User:     `Jane "J" <O'Neil> & co` + "`",
		BaseURL:  "http://localhost:3000",
		OldEmail: "Old@Example.com",
		NewEmail: "new@example.com",
		URL:      "http://localhost:3000/auth/verify-email?token=abc123",
	}

	got, err := renderEmailChange(templates, data)
	if err != nil {
		t.Fatal(err)
	}

	input, _ := json.Marshal(map[string]string{
		"user": data.User, "baseUrl": data.BaseURL, "oldEmail": data.OldEmail, "newEmail": data.NewEmail, "url": data.URL,
	})
	cmd := exec.Command(node, "-e", `
const { createRequire } = require("node:module");
const fs = require("node:fs");
const req = createRequire(process.argv[1] + "/apps/web/package.json");
const Handlebars = req("handlebars");
const template = fs.readFileSync(process.argv[1] + "/apps/web/templates/verifyEmailChange.html", "utf8");
process.stdout.write(Handlebars.compile(template)(JSON.parse(process.argv[2])));
`, root, string(input))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	want, err := cmd.Output()
	if err != nil {
		t.Fatalf("handlebars: %v %s", err, stderr.String())
	}
	if got != string(want) {
		t.Fatalf("rendering differs from Handlebars:\n%s\n---\n%s", got, want)
	}
}
