package migration

import (
	"context"
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// importPocket is importFromPocket.ts: the rows of a Pocket CSV export
// (title,url,time_added,cursor,tags,status) into a new "Imports" collection,
// oldest first.
func (h *Handler) importPocket(ctx context.Context, userID int, raw any) (result, error) {
	var backup []object
	for _, row := range parseCSV(jsString(raw)) {
		if truthy(row.get("url")) {
			backup = append(backup, row)
		}
	}
	total := float64(len(backup))
	if passed, err := h.passedLimit(ctx, userID, total); err != nil || passed {
		return tooMany, err
	}

	added := 0
	stopped := func(err error) (result, error) { return stop("Pocket", added, total, err) }

	collectionID, err := h.createCollection(ctx, userID, newCollection{name: "Imports"})
	if err != nil {
		return stopped(err)
	}
	// new Date(Number(link.time_added) * 1000) when time_added is set
	dateOf := func(row object) (float64, bool) {
		added, ok := row.get("time_added").(string)
		if !ok || added == "" {
			return 0, false
		}
		return js.TimeClip(js.Number(added) * 1000), true
	}
	sorted, err := oldestFirst(backup, h.Now(), func(row object) (float64, bool, error) {
		ms, dated := dateOf(row)
		return ms, dated, nil
	})
	if err != nil {
		return stopped(err)
	}
	for _, row := range sorted {
		url, ok := row.get("url").(string)
		if !ok || !validate.CanParseURL(jsTrim(url)) {
			continue
		}
		// This importer cuts before it trims.
		url = jsTrim(shortenText(url, 2047))
		l := newLink{collectionID: collectionID, order: collectionOrderStep, url: &url}

		name := ""
		if title, ok := row.get("title").(string); ok {
			name = jsTrim(shortenText(title, 254))
		}
		l.name = &name

		if ms, dated := dateOf(row); dated {
			// toISOString() throws on an invalid date, and Prisma refuses
			// years outside 0 to 9999.
			if l.importDate, err = importDate(ms); err != nil {
				return stopped(err)
			}
		}

		if tags, ok := row.get("tags").(string); ok && tags != "" {
			for _, tag := range strings.Split(tags, "|") {
				l.tags = append(l.tags, jsTrim(shortenText(tag, 50)))
			}
		}

		if _, err := h.createLink(ctx, userID, l); err != nil {
			return stopped(err)
		}
		added++
	}
	return success, nil
}

func (o object) get(key string) any {
	if v, ok := o[key]; ok {
		return v
	}
	return undefined
}

// Papa.parse(input, {header: true, skipEmptyLines: true}) of papaparse 5:
// the line ending and delimiter are guessed, the first row names the
// fields, and a row with more fields than names keeps the rest in
// "__parsed_extra". Values are strings.

// parseCSV is Papa.parse(input, {header: true, skipEmptyLines: true}).data.
func parseCSV(input string) []object {
	input = strings.TrimPrefix(input, "\uFEFF")
	newline := guessLineEndings(input)
	delimiter := guessDelimiter(input, newline)
	data := csvParser{delimiter: delimiter, newline: newline}.parse(input, 0)
	if len(data) > 0 {
		renameDuplicateHeaders(data[0])
	}

	var rows [][]string
	for _, row := range data {
		if !(len(row) == 1 && row[0] == "") {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	fields := rows[0]
	out := make([]object, 0, len(rows)-1)
	for _, source := range rows[1:] {
		row := object{}
		for j, value := range source {
			field := "__parsed_extra"
			if j < len(fields) {
				field = fields[j]
			}
			if field == "__parsed_extra" {
				extra, _ := row[field].([]any)
				row[field] = append(extra, value)
			} else {
				row[field] = value
			}
		}
		out = append(out, row)
	}
	return out
}

// renameDuplicateHeaders gives repeated field names a suffix: a, a_1, a_2.
func renameDuplicateHeaders(header []string) {
	count := map[string]int{}
	used := map[string]bool{}
	for _, h := range header {
		used[h] = true
	}
	for i, h := range header {
		if count[h] == 0 {
			count[h] = 1
		} else {
			suffix := count[h]
			var renamed string
			for {
				renamed = h + "_" + numberString(float64(suffix))
				suffix++
				if !used[renamed] {
					break
				}
			}
			used[renamed] = true
			header[i] = renamed
			count[h]++
		}
		used[h] = true
	}
}

// guessLineEndings looks at the first 1M characters, quoted text left out.
func guessLineEndings(input string) string {
	if units := 0; len(input) > 1<<20 {
		for i := 0; i < len(input); {
			if units >= 1<<20 {
				input = input[:i]
				break
			}
			r, size := decodeWTF8(input[i:])
			units++
			if r > 0xFFFF {
				units++
			}
			i += size
		}
	}
	// input.replace(/"([^]*?)"/gm, '')
	var b strings.Builder
	for {
		open := strings.IndexByte(input, '"')
		if open < 0 {
			break
		}
		end := strings.IndexByte(input[open+1:], '"')
		if end < 0 {
			break
		}
		b.WriteString(input[:open])
		input = input[open+1+end+1:]
	}
	b.WriteString(input)
	input = b.String()

	r := strings.Split(input, "\r")
	n := strings.Split(input, "\n")
	nAppearsFirst := len(n) > 1 && len(n[0]) < len(r[0])
	if len(r) == 1 || nAppearsFirst {
		return "\n"
	}
	withN := 0
	for _, part := range r {
		if strings.HasPrefix(part, "\n") {
			withN++
		}
	}
	if float64(withN) >= float64(len(r))/2 {
		return "\r\n"
	}
	return "\r"
}

// guessDelimiter picks the delimiter that splits the first 10 rows into the
// most fields with the steadiest count, "," when none does.
func guessDelimiter(input, newline string) string {
	best := ""
	var bestDelta, maxFieldCount float64
	for _, delimiter := range []string{",", "\t", "|", ";", "\x1e", "\x1f"} {
		preview := csvParser{delimiter: delimiter, newline: newline}.parse(input, 10)
		delta, avgFieldCount, empty := 0.0, 0.0, 0
		prev := -1
		for _, row := range preview {
			if len(row) == 1 && row[0] == "" {
				empty++
				continue
			}
			fieldCount := len(row)
			avgFieldCount += float64(fieldCount)
			if prev < 0 {
				prev = fieldCount
				continue
			}
			if fieldCount > 0 {
				d := fieldCount - prev
				if d < 0 {
					d = -d
				}
				delta += float64(d)
				prev = fieldCount
			}
		}
		if len(preview) > 0 {
			avgFieldCount /= float64(len(preview) - empty)
		}
		if (best == "" || delta <= bestDelta) && (best == "" || avgFieldCount > maxFieldCount) && avgFieldCount > 1.99 {
			best, bestDelta, maxFieldCount = delimiter, delta, avgFieldCount
		}
	}
	if best == "" {
		return ","
	}
	return best
}

// csvParser is papaparse's Parser with the default quote character.
type csvParser struct{ delimiter, newline string }

// parse returns the rows; preview, when not 0, stops after that many.
func (c csvParser) parse(input string, preview int) [][]string {
	if input == "" {
		return nil
	}
	delim, newline := c.delimiter, c.newline
	var data [][]string

	if !strings.Contains(input, `"`) {
		for i, line := range strings.Split(input, newline) {
			data = append(data, strings.Split(line, delim))
			if preview > 0 && i >= preview {
				return data[:preview]
			}
		}
		return data
	}

	indexFrom := func(s string, from int) int {
		if from > len(input) {
			return -1
		}
		if i := strings.Index(input[from:], s); i >= 0 {
			return from + i
		}
		return -1
	}
	unescape := func(s string) string { return strings.ReplaceAll(s, `""`, `"`) }

	cursor := 0
	var row []string
	nextDelim := indexFrom(delim, 0)
	nextNewline := indexFrom(newline, 0)
	quoteSearch := indexFrom(`"`, 0)

	saveRow := func(newCursor int) {
		cursor = newCursor
		data = append(data, row)
		row = nil
		nextNewline = indexFrom(newline, cursor)
	}
	finish := func(value string, set bool) [][]string {
		if !set {
			value = input[min(cursor, len(input)):]
		}
		row = append(row, value)
		data = append(data, row)
		return data
	}
	// extraSpaces is the length of white space alone between the closing
	// quote and index.
	extraSpaces := func(index int) int {
		if index == -1 || index < quoteSearch+1 {
			return 0
		}
		between := input[quoteSearch+1 : index]
		if between != "" && jsTrim(between) == "" {
			return len(between)
		}
		return 0
	}
	at := func(i int) byte {
		if i >= 0 && i < len(input) {
			return input[i]
		}
		return 0
	}
	substr := func(from, length int) string {
		from = min(max(from, 0), len(input))
		return input[from:min(from+length, len(input))]
	}

	for {
		if at(cursor) == '"' {
			quoteSearch = cursor
			cursor++
			for {
				quoteSearch = indexFrom(`"`, quoteSearch+1)
				if quoteSearch == -1 {
					// An unterminated quoted field runs to the end.
					return finish("", false)
				}
				if quoteSearch == len(input)-1 {
					return finish(unescape(input[cursor:quoteSearch]), true)
				}
				if at(quoteSearch+1) == '"' {
					quoteSearch++
					continue
				}
				if nextDelim != -1 && nextDelim < quoteSearch+1 {
					nextDelim = indexFrom(delim, quoteSearch+1)
				}
				if nextNewline != -1 && nextNewline < quoteSearch+1 {
					nextNewline = indexFrom(newline, quoteSearch+1)
				}
				checkUpTo := nextDelim
				if nextNewline != -1 {
					checkUpTo = min(nextDelim, nextNewline)
				}
				spaces := extraSpaces(checkUpTo)
				if substr(quoteSearch+1+spaces, len(delim)) == delim {
					row = append(row, unescape(input[cursor:quoteSearch]))
					cursor = quoteSearch + 1 + spaces + len(delim)
					if at(quoteSearch+1+spaces+len(delim)) != '"' {
						quoteSearch = indexFrom(`"`, cursor)
					}
					nextDelim = indexFrom(delim, cursor)
					nextNewline = indexFrom(newline, cursor)
					break
				}
				spaces = extraSpaces(nextNewline)
				if substr(quoteSearch+1+spaces, len(newline)) == newline {
					row = append(row, unescape(input[cursor:quoteSearch]))
					saveRow(quoteSearch + 1 + spaces + len(newline))
					nextDelim = indexFrom(delim, cursor)
					quoteSearch = indexFrom(`"`, cursor)
					if preview > 0 && len(data) >= preview {
						return data
					}
					break
				}
				// A quote inside the field that doesn't close it.
				quoteSearch++
			}
			continue
		}

		if nextDelim != -1 && (nextDelim < nextNewline || nextNewline == -1) {
			row = append(row, input[cursor:nextDelim])
			cursor = nextDelim + len(delim)
			nextDelim = indexFrom(delim, cursor)
			continue
		}
		if nextNewline != -1 {
			row = append(row, input[cursor:nextNewline])
			saveRow(nextNewline + len(newline))
			if preview > 0 && len(data) >= preview {
				return data
			}
			continue
		}
		break
	}
	return finish("", false)
}
