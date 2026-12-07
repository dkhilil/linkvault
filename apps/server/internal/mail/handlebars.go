package mail

import "strings"

// The HTML templates were filled with Handlebars by the Next.js app; each one
// only has plain {{name}} placeholders, which are replaced here so the mails
// stay the same byte for byte.

// handlebarsEscape escapes like Handlebars' {{value}} (so "=" in a link
// becomes &#x3D;).
var handlebarsEscape = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;", "`", "&#x60;", "=", "&#x3D;",
).Replace
