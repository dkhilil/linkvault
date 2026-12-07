package rss

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// feedLinks is how many of the newest links the feed lists.
const feedLinks = 20

type feedItem struct {
	name, description, url string
	createdAt              time.Time
}

// collectionFeed is GET /public/collections/{id}/rss: the newest links of a
// public collection as RSS, byte for byte what the `rss` npm package wrote.
func (h *Handler) collectionFeed(w http.ResponseWriter, r *http.Request) {
	id := js.Number(r.PathValue("id"))
	if math.IsInf(id, 0) || id != math.Trunc(id) || id <= 0 {
		notFound(w)
		return
	}
	if !api.PrismaInt(id) {
		serverError(w, r, fmt.Errorf("collection id %q is beyond Prisma's Int", r.PathValue("id")))
		return
	}
	ctx := r.Context()

	var name, description string
	err := h.Pool.QueryRow(ctx, `SELECT name, description FROM "Collection" WHERE id = $1 AND "isPublic"`, int(id)).Scan(&name, &description)
	if errors.Is(err, pgx.ErrNoRows) {
		notFound(w)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	rows, err := h.Pool.Query(ctx, `SELECT name, description, COALESCE(url, ''), "createdAt" FROM "Link"
		WHERE "collectionId" = $1 ORDER BY id DESC LIMIT $2`, int(id), feedLinks)
	if err != nil {
		serverError(w, r, err)
		return
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (feedItem, error) {
		var it feedItem
		var createdAt js.Time
		err := row.Scan(&it.name, &it.description, &it.url, &createdAt)
		it.createdAt = createdAt.Time
		return it, err
	})
	if err != nil {
		serverError(w, r, err)
		return
	}

	// The scheme a proxy in front reports, as Next.js saw it behind this
	// server's proxy.
	proto := r.Header.Get("X-Forwarded-Proto")
	if proto == "" {
		proto = "http"
		if r.TLS != nil {
			proto = "https"
		}
	}
	siteURL := proto + "://" + r.Host + "/public/collections/" + strconv.Itoa(int(id))

	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(http.StatusOK)
	io.WriteString(w, feedXML(name, description, siteURL, items, h.Now()))
}

// serverError is Next.js's answer to a route that threw: plain text, not
// the API's JSON, which feed readers wouldn't expect either.
func serverError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	w.Header()["Content-Type"] = nil
	w.WriteHeader(http.StatusInternalServerError)
	io.WriteString(w, "Internal Server Error")
}

// notFound is Next.js's res.status(404).end("Not Found"): no Content-Type.
func notFound(w http.ResponseWriter) {
	w.Header()["Content-Type"] = nil
	w.WriteHeader(http.StatusNotFound)
	io.WriteString(w, "Not Found")
}

// feedXML is `new RSS({title, description, site_url, feed_url})` with an
// item({title, description, url, date}) per link, then xml({indent: true}).
func feedXML(title, description, siteURL string, items []feedItem, now time.Time) string {
	if title == "" {
		title = "Untitled RSS Feed"
	}
	if description == "" {
		description = title
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><rss xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:content="http://purl.org/rss/1.0/modules/content/" xmlns:atom="http://www.w3.org/2005/Atom" version="2.0">` + "\n")
	b.WriteString("    <channel>\n")
	b.WriteString("        <title>" + cdata(title) + "</title>\n")
	b.WriteString("        <description>" + cdata(description) + "</description>\n")
	b.WriteString("        <link>" + escapeXML(siteURL) + "</link>\n")
	b.WriteString("        <generator>RSS for Node</generator>\n")
	b.WriteString("        <lastBuildDate>" + utcString(now) + "</lastBuildDate>\n")
	b.WriteString(`        <atom:link href="` + escapeXML(siteURL+"/rss") + `" rel="self" type="application/rss+xml"/>` + "\n")
	for _, it := range items {
		name := it.name
		if name == "" {
			name = "No title"
		}
		b.WriteString("        <item>\n")
		b.WriteString("            <title>" + cdata(name) + "</title>\n")
		if it.description != "" {
			b.WriteString("            <description>" + cdata(it.description) + "</description>\n")
		}
		// Without a URL, the guid is the title and no permalink.
		guid, permalink := it.url, "true"
		if it.url != "" {
			b.WriteString("            <link>" + escapeXML(it.url) + "</link>\n")
		} else {
			guid, permalink = name, "false"
		}
		b.WriteString(`            <guid isPermaLink="` + permalink + `">` + escapeXML(guid) + "</guid>\n")
		b.WriteString("            <pubDate>" + utcString(it.createdAt) + "</pubDate>\n")
		b.WriteString("        </item>\n")
	}
	b.WriteString("    </channel>\n")
	b.WriteString("</rss>")
	return b.String()
}

// cdata is the xml package's CDATA section: "]]>" splits it in two.
func cdata(s string) string {
	return "<![CDATA[" + strings.ReplaceAll(s, "]]>", "]]]]><![CDATA[>") + "]]>"
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", `"`, "&quot;", "'", "&apos;", "<", "&lt;", ">", "&gt;")

// escapeXML is the xml package's escapeForXML.
func escapeXML(s string) string { return xmlEscaper.Replace(s) }

// utcString is Date.prototype.toUTCString.
func utcString(t time.Time) string { return t.UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT") }
