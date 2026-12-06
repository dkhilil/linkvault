package links

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
)

const deprecatedMessage = "This route is deprecated, please use the new /api/v1/search route instead, for more info please refer to the api documentation."

// Sort orders of Sort in packages/types/global.ts.
const (
	sortDateNewestFirst = 0
	sortDateOldestFirst = 1
	sortNameAZ          = 2
	sortNameZA          = 3
	sortCustom          = 4
)

type orderKey struct {
	column string
	desc   bool
}

// queryOption is `req.query.x ? Number(req.query.x) : undefined` tested for
// truthiness again by getLinks: set unless missing, empty, 0 or NaN (a
// repeated parameter is an array, whose Number is NaN).
func queryOption(r *http.Request, key string) (float64, bool) {
	n := api.QueryNumber(r, key)
	return n, n != 0 && !math.IsNaN(n)
}

// list is getLinks, the list the web app used before /api/v1/search. Its
// Prisma filter is ported as Prisma compiled it: filters left empty drop out
// of the OR, so tagId, pinnedOnly and searchQueryString each narrow the list
// only when given, and together match a link meeting any of them.
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	if h.Settings.DisableDeprecatedRoutes {
		httpx.Response(w, http.StatusBadRequest, deprecatedMessage)
		return
	}
	ctx := r.Context()

	sort := api.QueryNumber(r, "sort")
	cursor, hasCursor := queryOption(r, "cursor")
	collectionID, hasCollection := queryOption(r, "collectionId")
	tagID, hasTag := queryOption(r, "tagId")
	pinned, _ := api.QueryString(r, "pinnedOnly")
	pinnedOnly := pinned == "true"
	var search string
	if values := r.URL.Query()["searchQueryString"]; len(values) > 1 {
		httpx.ServerError(w, r, fmt.Errorf("searchQueryString given %d times", len(values)))
		return
	} else if len(values) == 1 {
		search = values[0]
	}

	ids, err := api.AccessibleCollectionIDs(ctx, h.Pool, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	args := []any{ids.Accessible}
	param := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	userParam := ""
	userID := func() string {
		if userParam == "" {
			userParam = param(user.ID)
		}
		return userParam
	}
	// idParam is an Int filter on id: a fraction matches nothing.
	idParam := func(n float64, column string) (string, error) {
		id, ok, err := prismaID(n)
		if !ok {
			return "false", err
		}
		return column + " = " + param(id), nil
	}

	where := []string{`l."collectionId" = ANY($1)`}
	if hasCollection {
		cond, err := idParam(collectionID, `l."collectionId"`)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		where = append(where, cond)
	}

	var anyOf []string
	if hasTag {
		cond, err := idParam(tagID, "lt.\"B\"")
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		anyOf = append(anyOf, `EXISTS (SELECT 1 FROM "_LinkToTag" lt WHERE lt."A" = l.id AND `+cond+`)`)
	}
	if pinnedOnly {
		anyOf = append(anyOf, `EXISTS (SELECT 1 FROM "_PinnedLinks" p WHERE p."A" = l.id AND p."B" = `+userID()+`)`)
	}
	if search != "" {
		// Prisma's contains: LIKE's wildcards in the search stay wildcards.
		pattern := param("%" + search + "%")
		members := param(ids.Member)
		anyOf = append(anyOf,
			`l.name ILIKE `+pattern,
			`l.url ILIKE `+pattern,
			`l.description ILIKE `+pattern,
			`EXISTS (SELECT 1 FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B"
				WHERE lt."A" = l.id AND t.name ILIKE `+pattern+` AND (t."ownerId" = `+userID()+` OR EXISTS (
					SELECT 1 FROM "_LinkToTag" tl JOIN "Link" tagged ON tagged.id = tl."A"
					WHERE tl."B" = t.id AND tagged."collectionId" = ANY(`+members+`))))`)
	}
	if len(anyOf) > 0 {
		where = append(where, "("+strings.Join(anyOf, " OR ")+")")
	}

	order := []orderKey{{"id", true}}
	switch {
	case sort == sortDateOldestFirst:
		order = []orderKey{{"id", false}}
	case sort == sortNameAZ:
		order = []orderKey{{"name", false}}
	case sort == sortNameZA:
		order = []orderKey{{"name", true}}
	// A link's order only places it against the others in its own
	// collection, so the custom order applies only when one collection is
	// listed.
	case sort == sortCustom && hasCollection:
		order = []orderKey{{`"collectionOrder"`, true}, {"id", true}}
	}

	take := h.Config.PaginationTake
	if hasCursor {
		id, ok, err := prismaID(cursor)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if !ok {
			where = append(where, "false")
		} else {
			where = append(where, cursorCondition(order, param(id)))
		}
		// Prisma's skip: 1 drops the first row, the cursor's own.
		take++
	}

	orderBy := make([]string, len(order))
	for i, k := range order {
		orderBy[i] = "l." + k.column
		if k.desc {
			orderBy[i] += " DESC"
		}
	}
	links, err := models.LoadLinks(ctx, h.Pool, models.LinkQuery{
		Where:    strings.Join(where, " AND "),
		Args:     args,
		OrderBy:  strings.Join(orderBy, ", "),
		Limit:    take,
		WithText: true,
		PinnedBy: user.ID,
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if hasCursor && len(links) > 0 {
		links = links[1:]
	}
	if links == nil {
		links = []models.Link{}
	}
	httpx.Response(w, http.StatusOK, links)
}

// cursorCondition is Prisma's cursor: the rows from the cursor link's place
// in the order on, the cursor link included; none when it doesn't exist.
func cursorCondition(order []orderKey, param string) string {
	var or []string
	for i, k := range order {
		var and []string
		for _, prev := range order[:i] {
			and = append(and, "l."+prev.column+" = cur."+prev.column)
		}
		op := ">"
		if k.desc {
			op = "<"
		}
		if i == len(order)-1 {
			op += "="
		}
		and = append(and, "l."+k.column+" "+op+" cur."+k.column)
		or = append(or, "("+strings.Join(and, " AND ")+")")
	}
	return `EXISTS (SELECT 1 FROM "Link" cur WHERE cur.id = ` + param + ` AND (` + strings.Join(or, " OR ") + `))`
}
