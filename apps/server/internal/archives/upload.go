package archives

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/links"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// acceptedTypes is ACCEPTED_TYPES of UploadFileSchema, the types it lets
// through before the routes narrow them down by format.
var acceptedTypes = []string{"image/jpeg", "image/jpg", "image/png", "application/pdf", "text/plain", "text/html"}

// allowedTypes are the types each format may be uploaded as.
var allowedTypes = map[float64][]string{
	formatPNG:      {"image/png"},
	formatJPEG:     {"image/jpg", "image/jpeg"},
	formatPDF:      {"application/pdf"},
	formatMonolith: {"text/html"},
}

// previewTypes are what a preview may be uploaded as, whatever the format.
var previewTypes = []string{"image/png", "image/jpg", "image/jpeg"}

// urlSchema is the url field of UploadFileSchema; the file is checked by
// checkFile, the format before the form is read.
var urlSchema = validate.Object(validate.Field{Name: "url", Schema: validate.Optional(validate.URL(validate.String().Trim().Max(2048)))})

// tooLarge is the answer to a body formidable refused, or one without a
// file.
func (h *Handler) tooLarge() string {
	return fmt.Sprintf("Sorry, we couldn't process your file. Please ensure it doesn't exceed %sMB.", jsString(h.Settings.MaxFileMB))
}

// upload is a form that passed readUpload.
type upload struct {
	file *uploadedFile
	url  *string // the url field, nil when missing
	// shouldFetch: the url is one the server may fetch its title from.
	shouldFetch bool
}

// readUpload reads the form and checks its file against UploadFileSchema
// and the types allowed (withURL: and its url field), or gives the message
// to answer 400 with.
func (h *Handler) readUpload(r *http.Request, allowed []string, withURL bool) (*upload, string) {
	f, err := parseForm(r, h.Settings.MaxFileMB*1024*1024)
	if err != nil {
		return nil, h.tooLarge()
	}
	u := &upload{file: f.file("file")}
	if u.file == nil {
		return nil, h.tooLarge()
	}
	if v, ok := f.field("url"); ok && withURL {
		u.url = &v
	}

	// isUrlSafeForServerSideFetch ran before the schema, and threw
	// "Invalid URL" for a URL it couldn't parse.
	if u.url != nil && *u.url != "" {
		err := h.Fetch.CheckURL(r.Context(), *u.url)
		var unsafe *safefetch.UnsafeURLError
		if err != nil && !errors.As(err, &unsafe) {
			return nil, err.Error()
		}
		u.shouldFetch = err == nil
	}

	// The zod refinements of UploadFileSchema.file, in their order; its
	// "MB" is really bytes.
	maxBytes := h.Settings.MaxFileMB * 1024 * 1024
	if !(float64(len(u.file.Data)) <= maxBytes) {
		return nil, fmt.Sprintf("Error: Max file size is %sMB. [file]", jsString(maxBytes))
	}
	if !slices.Contains(acceptedTypes, u.file.Mimetype) {
		return nil, "Error: Only " + strings.Join(acceptedTypes, ", ") + " files are accepted. [file]"
	}
	if u.url != nil {
		if _, problem := validate.Parse(urlSchema, map[string]any{"url": *u.url}); problem != "" {
			return nil, problem
		}
	}

	// validateFile, whose size check formidable already made.
	if !slices.Contains(allowed, u.file.Mimetype) {
		return nil, fmt.Sprintf("Sorry, we couldn't process your file. Please ensure it's in [%s] format and doesn't exceed %sMB.",
			strings.Join(allowed, ", "), jsString(h.Settings.MaxFileMB))
	}
	return u, ""
}

// linkLimitMessage is verifyLinkLimit: the error once the user's own
// collections hold more than MAX_LINKS_PER_USER links, "" before.
func (h *Handler) linkLimitMessage(ctx context.Context, userID int) (string, error) {
	var count float64
	err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId" WHERE c."ownerId" = $1`,
		userID).Scan(&count)
	if err != nil || !(count > h.Settings.MaxLinksPerUser) {
		return "", err
	}
	return fmt.Sprintf("Each collection owner can only have a maximum of %s Links.", jsString(h.Settings.MaxLinksPerUser)), nil
}

// kind is what the uploaded file's type says it is.
type kind struct{ pdf, image, html bool }

func kindOf(mimetype string) kind {
	return kind{
		pdf:   strings.Contains(mimetype, "pdf"),
		image: strings.Contains(mimetype, "image"),
		html:  mimetype == "text/html",
	}
}

// store makes the preview of an image and stores the file, unless only a
// preview was uploaded.
func (h *Handler) store(ctx context.Context, k kind, isPreview bool, data []byte, collectionID, linkID int, path string) error {
	if k.image {
		if err := h.Storage.CreateFolder(ctx, "archives/preview/"+strconv.Itoa(collectionID)); err != nil {
			return err
		}
		h.previews().Generate(ctx, data, collectionID, linkID)
	}
	if !isPreview {
		// createFile reported a failed write without throwing, and the
		// link was pointed at the file all the same.
		if err := h.Storage.Write(ctx, path, data); err != nil {
			slog.Error("could not write an uploaded file", "path", path, "error", err)
		}
	}
	return nil
}

// saveFile records the stored file on the link (the routes' link.update)
// and returns the link as updated. created also ends the guard the new
// link was made with and refreshes its search vector.
func (h *Handler) saveFile(ctx context.Context, k kind, isPreview, created bool, linkID int, path string) (models.Link, error) {
	sets := []string{`"clientSide" = true`, `"updatedAt" = $2`}
	args := []any{linkID, h.now()}
	set := func(column, value string) {
		args = append(args, value)
		sets = append(sets, column+" = $"+strconv.Itoa(len(args)))
	}
	if k.pdf {
		set("preview", "unavailable")
	}
	if k.image && !isPreview {
		set("image", path)
	}
	if k.pdf {
		set("pdf", path)
	}
	if k.html && !isPreview {
		set("monolith", path)
	}
	if created {
		sets = append(sets, `"lastPreserved" = NULL`, `"indexVersion" = NULL`)
	}

	var link models.Link
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "Link" SET `+strings.Join(sets, ", ")+` WHERE id = $1`, args...); err != nil {
			return err
		}
		loaded, err := models.LoadLinks(ctx, tx, models.LinkQuery{Where: "l.id = $1", Args: []any{linkID}, WithText: true})
		if err != nil {
			return err
		}
		if len(loaded) == 0 {
			return errLinkGone
		}
		link = loaded[0]
		if !created {
			return nil
		}
		// The response is the link as updated; the worker would have
		// indexed it later, here it is searchable at once.
		return searchindex.Refresh(ctx, tx, []int{linkID})
	})
	return link, err
}

var errLinkGone = errors.New("Link not found.")

// uploadLink makes a link of an uploaded file (POST /api/v1/archives), in
// the user's Unorganized collection, named after the page at the url field
// or the uploaded page's title.
func (h *Handler) uploadLink(w http.ResponseWriter, r *http.Request) {
	if h.DemoBlocked(w) {
		return
	}
	format := api.QueryNumber(r, "format")
	suffix := suffix(format)
	isPreview := queryBool(r, "preview")
	if suffix == "" {
		httpx.Response(w, http.StatusUnauthorized, "Missing format")
		return
	}
	if format == formatReadability {
		httpx.Response(w, http.StatusBadRequest, "This format cannot be uploaded.")
		return
	}

	user, ok := h.User(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if message, err := h.linkLimitMessage(ctx, user.ID); err != nil {
		httpx.ServerError(w, r, err)
		return
	} else if message != "" {
		httpx.Response(w, http.StatusBadRequest, message)
		return
	}

	u, problem := h.readUpload(r, allowedTypes[format], true)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}

	collection, err := links.DefaultCollection(ctx, h.Deps, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	file := u.file
	k := kindOf(file.Mimetype)
	title := ""
	if u.url != nil && *u.url != "" && (u.shouldFetch || k.html) {
		content := ""
		if k.html && !isPreview {
			content = string(file.Data)
		}
		title, _ = safefetch.TitleAndHeaders(ctx, h.Fetch, *u.url, content)
	}

	var linkID int
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		order, err := links.NextCollectionOrder(ctx, tx, collection.ID)
		if err != nil {
			return err
		}
		now := h.now()
		// lastPreserved keeps the worker off the link while the file is
		// stored.
		return tx.QueryRow(ctx, `INSERT INTO "Link" (name, "collectionOrder", "createdById", "collectionId", url, "lastPreserved",
			"indexVersion", "createdAt", "updatedAt") VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8) RETURNING id`,
			title, order, user.ID, collection.ID, u.url, time.Unix(0, 0).UTC(), searchindex.Version, now).Scan(&linkID)
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	path := "archives/" + strconv.Itoa(collection.ID) + "/" + strconv.Itoa(linkID) + suffix
	if err := h.store(ctx, k, isPreview, file.Data, collection.ID, linkID, path); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	link, err := h.saveFile(ctx, k, isPreview, true, linkID, path)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	linkType := "webpage"
	if k.pdf {
		linkType = "pdf"
	} else if k.image {
		linkType = "image"
	}
	h.Analytics.Capture(r, user.ID, user.ShareUsageAnalytics, "link_created", map[string]any{"type": linkType})
	httpx.Response(w, http.StatusOK, links.Scalars(link))
}

// userCanUploadToLink: the owner may, and members who may edit the
// collection's links, or add to it when they added the link.
func userCanUploadToLink(c *api.CollectionAccess, userID int, linkCreatedByID *int) bool {
	if c == nil {
		return false
	}
	if c.OwnerID == userID {
		return true
	}
	m := c.Member(userID)
	if m == nil {
		return false
	}
	return m.CanUpdate || (m.CanCreate && linkCreatedByID != nil && *linkCreatedByID == userID)
}

// upload stores a format of an existing link, or only its preview
// (POST /api/v1/archives/{linkId}).
func (h *Handler) upload(w http.ResponseWriter, r *http.Request) {
	if h.DemoBlocked(w) {
		return
	}
	linkID := js.Number(r.PathValue("linkId"))
	format := api.QueryNumber(r, "format")
	suffix := suffix(format)
	isPreview := queryBool(r, "preview")
	// A fraction is refused here: Prisma cut it to the id of a link, and
	// the route stored the file under the fraction (archives/1/2.5.pdf),
	// where nothing reads or deletes it.
	if linkID == 0 || math.IsNaN(linkID) || suffix == "" || linkID != math.Trunc(linkID) {
		httpx.Response(w, http.StatusUnauthorized, "Invalid parameters.")
		return
	}
	if format == formatReadability {
		httpx.Response(w, http.StatusBadRequest, "This format cannot be uploaded.")
		return
	}

	user, ok := h.User(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id, err := prismaID(linkID)
	if err != nil {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return
	}
	access, err := api.LinkPermission(ctx, h.Pool, id)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	var createdByID *int
	var image *string
	err = h.Pool.QueryRow(ctx, `SELECT "createdById", image FROM "Link" WHERE id = $1`, id).Scan(&createdByID, &image)
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		httpx.ServerError(w, r, err)
		return
	}
	if !userCanUploadToLink(access, user.ID, createdByID) {
		httpx.Response(w, http.StatusBadRequest, "Collection is not accessible.")
		return
	}
	if !found {
		httpx.Response(w, http.StatusBadRequest, "Link not found.")
		return
	}
	// A screenshot is a PNG or a JPEG, not both.
	if image != nil && !isPreview && ((strings.HasSuffix(*image, "jpeg") && format == formatPNG) || (strings.HasSuffix(*image, "png") && format == formatJPEG)) {
		httpx.Response(w, http.StatusBadRequest, "PNG or JPEG file already exists.")
		return
	}
	if message, err := h.linkLimitMessage(ctx, user.ID); err != nil {
		httpx.ServerError(w, r, err)
		return
	} else if message != "" {
		httpx.Response(w, http.StatusBadRequest, message)
		return
	}

	allowed := allowedTypes[format]
	if isPreview {
		allowed = previewTypes
	}
	u, problem := h.readUpload(r, allowed, false)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}

	var exists bool
	if err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "Link" WHERE id = $1)`, id).Scan(&exists); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !exists {
		httpx.Response(w, http.StatusBadRequest, "Link not found.")
		return
	}

	k := kindOf(u.file.Mimetype)
	path := "archives/" + strconv.Itoa(access.ID) + "/" + strconv.Itoa(id) + suffix
	if err := h.store(ctx, k, isPreview, u.file.Data, access.ID, id, path); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	link, err := h.saveFile(ctx, k, isPreview, false, id, path)
	if errors.Is(err, errLinkGone) {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return
	} else if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, links.Scalars(link))
}
