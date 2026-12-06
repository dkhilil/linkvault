package links

import (
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

var tagsSchema = validate.Array(validate.Object(
	validate.Field{Name: "id", Schema: validate.Optional(validate.Number())},
	validate.Field{Name: "name", Schema: validate.String().Trim().Max(50)},
))

// postLinkSchema is PostLinkSchema of packages/lib/schemaValidation.ts.
var postLinkSchema = validate.Object(
	validate.Field{Name: "type", Schema: validate.Nullish(validate.Enum("url", "pdf", "image"))},
	validate.Field{Name: "url", Schema: validate.Optional(validate.URL(validate.String().Trim().Max(2048)))},
	validate.Field{Name: "name", Schema: validate.Optional(validate.String().Trim().Max(2048))},
	validate.Field{Name: "description", Schema: validate.Optional(validate.String().Trim().Max(2048))},
	validate.Field{Name: "image", Schema: validate.Optional(validate.Enum("jpeg", "png"))},
	validate.Field{Name: "collection", Schema: validate.Optional(validate.Object(
		validate.Field{Name: "id", Schema: validate.Optional(validate.Number())},
		validate.Field{Name: "name", Schema: validate.Optional(validate.String().Trim().Max(2048))},
	))},
	validate.Field{Name: "tags", Schema: validate.Optional(tagsSchema)},
)

// updateLinkSchema is UpdateLinkSchema.
var updateLinkSchema = validate.Object(
	validate.Field{Name: "id", Schema: validate.Number()},
	validate.Field{Name: "name", Schema: validate.Nullish(validate.String().Trim().Max(2048))},
	validate.Field{Name: "url", Schema: validate.Nullish(validate.String().Trim().Max(2048))},
	validate.Field{Name: "description", Schema: validate.Nullish(validate.String().Trim().Max(2048))},
	validate.Field{Name: "icon", Schema: validate.Nullish(validate.String().Trim().Max(50))},
	validate.Field{Name: "iconWeight", Schema: validate.Nullish(validate.String().Trim().Max(50))},
	validate.Field{Name: "color", Schema: validate.Nullish(validate.String().Trim().Max(50))},
	validate.Field{Name: "collection", Schema: validate.Object(
		validate.Field{Name: "id", Schema: validate.Number()},
		validate.Field{Name: "ownerId", Schema: validate.Number()},
	)},
	validate.Field{Name: "tags", Schema: tagsSchema},
	validate.Field{Name: "pinnedBy", Schema: validate.Optional(validate.Array(validate.Optional(validate.Object(
		validate.Field{Name: "id", Schema: validate.Optional(validate.Number())},
	))))},
)

// updateLinkOrderSchema is UpdateLinkOrderSchema.
var updateLinkOrderSchema = validate.Object(
	validate.Field{Name: "beforeId", Schema: validate.Optional(validate.Number())},
)

// linkArchiveActionSchema is LinkArchiveActionSchema.
var linkArchiveActionSchema = validate.Object(
	validate.Field{Name: "linkIds", Schema: validate.Optional(validate.Array(validate.Number()))},
)
