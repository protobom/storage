// --------------------------------------------------------------
// SPDX-FileCopyrightText: Copyright © 2026 The Protobom Authors
// SPDX-FileType: SOURCE
// SPDX-License-Identifier: Apache-2.0
// --------------------------------------------------------------

package schemas_test

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/protobom/protobom/pkg/sbom"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// These tests keep the SQL schemas in step with the protobom data model. They
// read the model from the descriptors of the protobom version in go.mod, so a
// dependency bump that adds a message, a field or an enum value fails here
// until the schemas and their README say where it goes.

// layout says where one schema file keeps each part of the protobom model.
//
// A place is written "table", "table.column" or "table.column.element", the
// last one naming an element of a tuple column.
type layout struct {
	// messages maps a proto message to the places that hold its fields. A
	// field is looked up under its own name in every one of them.
	messages map[string][]string

	// fields gives the place of the fields that are not stored under their own
	// name in the place of their message, keyed "Message.field". A field kept
	// in several places lists them all, separated by spaces.
	fields map[string]string

	// unmodeled lists the fields the schema leaves out, with the reason.
	unmodeled map[string]string

	// file is the name of the schema file under sql/.
	file string
}

// relationalMessages returns the tables of the model's messages in the ANSI
// and PostgreSQL schemas.
func relationalMessages() map[string][]string {
	return map[string][]string{
		"Document":          {"documents"},
		"Metadata":          {"metadata"},
		"DocumentType":      {"document_types"},
		"Tool":              {"tools"},
		"SourceData":        {"source_data"},
		"NodeList":          {"node_lists"},
		"Node":              {"nodes"},
		"Edge":              {"edges"},
		"ExternalReference": {"external_references"},
		"Property":          {"node_properties"},
		"Person":            {"persons"},
	}
}

// relationalFields returns the fields that the ANSI and PostgreSQL schemas
// store in a child table or under a different column name.
func relationalFields() map[string]string {
	return map[string]string{
		"Document.metadata":        "metadata",
		"Document.node_list":       "node_lists",
		"Metadata.id":              "metadata.document_id",
		"Metadata.tools":           "tools",
		"Metadata.authors":         "persons.metadata_id",
		"Metadata.documentTypes":   "document_types",
		"Metadata.source_data":     "source_data",
		"SourceData.hashes":        "source_data_hashes",
		"NodeList.nodes":           "node_list_nodes",
		"NodeList.edges":           "edges",
		"Node.suppliers":           "persons.supplier_of_node_id",
		"Node.originators":         "persons.originator_of_node_id",
		"Node.external_references": "external_references",
		"Node.identifiers":         "node_identifiers",
		"Node.hashes":              "node_hashes",
		"Node.primary_purpose":     "node_purposes",
		"Node.properties":          "node_properties",
		"Edge.from":                "edges.from_node_id",
		"Edge.to":                  "edge_targets",
		"ExternalReference.hashes": "external_reference_hashes",
		"Person.contacts":          "persons.contact_of_person_id",
	}
}

// noJSONFields returns the fields of the schema without JSON columns, where
// the string lists move from a JSON column to a child table.
func noJSONFields() map[string]string {
	fields := relationalFields()
	fields["Node.licenses"] = "node_licenses"
	fields["Node.attribution"] = "node_attributions"
	fields["Node.file_types"] = "node_file_types"
	fields["NodeList.root_elements"] = "node_list_roots"

	return fields
}

// clickhouseLayout returns the layout of the denormalized ClickHouse schema,
// which folds the metadata into the documents table and the collections of a
// node into tuple columns.
func clickhouseLayout() layout {
	return layout{
		file: "schema.clickhouse.sql",
		messages: map[string][]string{
			"Document":          {"documents"},
			"Metadata":          {"documents"},
			"DocumentType":      {"documents.document_types"},
			"Tool":              {"documents.tools"},
			"SourceData":        {"documents"},
			"NodeList":          {"documents"},
			"Node":              {"nodes"},
			"Edge":              {"edges"},
			"ExternalReference": {"nodes.external_references"},
			"Property":          {"nodes.properties"},
			"Person":            {"documents.authors", "nodes.suppliers", "nodes.originators"},
		},
		fields: map[string]string{
			"Document.metadata":      "documents",
			"Document.node_list":     "documents",
			"Metadata.documentTypes": "documents.document_types",
			"Metadata.date":          "documents.created_date",
			"Metadata.source_data":   "documents.source_format",
			"SourceData.format":      "documents.source_format",
			"SourceData.size":        "documents.source_size",
			"SourceData.uri":         "documents.source_uri",
			"SourceData.hashes":      "documents.source_hashes",
			"NodeList.nodes":         "nodes",
			"NodeList.edges":         "edges",
			"Node.primary_purpose":   "nodes.purposes",
			"Edge.from":              "edges.from_node_id",
			"Edge.to":                "edges.to_node_ids",
			"Person.is_software_agent": "documents.authors_is_software_agent " +
				"nodes.suppliers_is_software_agent nodes.originators_is_software_agent",
		},
		unmodeled: map[string]string{
			"Person.contacts": "recursive, kept only in the document blob",
		},
	}
}

// layouts returns the layout of every schema file under sql/.
func layouts() []layout {
	return []layout{
		{file: "schema.ansi.sql", messages: relationalMessages(), fields: relationalFields()},
		{file: "schema.ansi-no-json.sql", messages: relationalMessages(), fields: noJSONFields()},
		{file: "schema.postgres.sql", messages: relationalMessages(), fields: relationalFields()},
		clickhouseLayout(),
	}
}

// modelFile returns the descriptor of the proto file that defines the model.
func modelFile() protoreflect.FileDescriptor {
	return (&sbom.Document{}).ProtoReflect().Descriptor().ParentFile()
}

// modelMessages returns the messages that make up a stored document: Document
// and every message of the model reachable from it.
func modelMessages() []protoreflect.MessageDescriptor {
	var (
		messages []protoreflect.MessageDescriptor
		visit    func(msg protoreflect.MessageDescriptor)
	)

	seen := map[protoreflect.FullName]bool{}

	visit = func(msg protoreflect.MessageDescriptor) {
		// Map entries and messages of other files, such as Timestamp, are
		// stored as plain values and have no fields of their own to place.
		if seen[msg.FullName()] || msg.IsMapEntry() || msg.ParentFile() != modelFile() {
			return
		}

		seen[msg.FullName()] = true
		messages = append(messages, msg)

		fields := msg.Fields()
		for idx := range fields.Len() {
			if sub := fields.Get(idx).Message(); sub != nil {
				visit(sub)
			}
		}
	}

	visit((&sbom.Document{}).ProtoReflect().Descriptor())

	return messages
}

// modelFields returns the name of every field of the model, as "Message.field".
func modelFields() []string {
	var names []string

	for _, msg := range modelMessages() {
		fields := msg.Fields()
		for idx := range fields.Len() {
			names = append(names, string(msg.Name())+"."+string(fields.Get(idx).Name()))
		}
	}

	return names
}

// modelEnums returns every enum the model defines, nested ones included.
func modelEnums() []protoreflect.EnumDescriptor {
	var (
		enums []protoreflect.EnumDescriptor
		visit func(messages protoreflect.MessageDescriptors)
	)

	collect := func(found protoreflect.EnumDescriptors) {
		for idx := range found.Len() {
			enums = append(enums, found.Get(idx))
		}
	}

	visit = func(messages protoreflect.MessageDescriptors) {
		for idx := range messages.Len() {
			collect(messages.Get(idx).Enums())
			visit(messages.Get(idx).Messages())
		}
	}

	collect(modelFile().Enums())
	visit(modelFile().Messages())

	return enums
}

// balanced returns the text up to the parenthesis that closes one opened just
// before it.
func balanced(text string) string {
	depth := 1

	for idx, char := range text {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
		default:
		}

		if depth == 0 {
			return text[:idx]
		}
	}

	return text
}

// splitTopLevel splits text on the commas that are outside any parentheses.
func splitTopLevel(text string) []string {
	var parts []string

	depth, start := 0, 0

	for idx, char := range text {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, text[start:idx])
				start = idx + 1
			}
		default:
		}
	}

	return append(parts, text[start:])
}

// firstWords returns the first word of each definition in a comma separated
// list: the column names of a table body or the element names of a tuple.
// Constraints and indexes are left out.
func firstWords(list string) map[string]string {
	notColumns := []string{"PRIMARY", "CONSTRAINT", "FOREIGN", "UNIQUE", "INDEX", "CHECK"}
	words := map[string]string{}

	for _, definition := range splitTopLevel(list) {
		name, rest, _ := strings.Cut(strings.TrimSpace(definition), " ")
		if name == "" || slices.Contains(notColumns, strings.ToUpper(name)) {
			continue
		}

		words[name] = rest
	}

	return words
}

// parseSchema returns the places a schema file defines: its tables, their
// columns, whether created with the table or added to it later, and the
// elements of their tuple columns.
func parseSchema(ddl string) map[string]bool {
	const tuple = "Tuple("

	ddl = regexp.MustCompile(`--[^\n]*`).ReplaceAllString(ddl, "")
	places := map[string]bool{}
	createTable := regexp.MustCompile(`(?i)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(\w+)\s*\(`)

	for _, match := range createTable.FindAllStringSubmatchIndex(ddl, -1) {
		table := ddl[match[2]:match[3]]
		places[table] = true

		for column, definition := range firstWords(balanced(ddl[match[1]:])) {
			places[table+"."+column] = true

			_, elements, isTuple := strings.Cut(definition, tuple)
			if !isTuple {
				continue
			}

			for element := range firstWords(balanced(elements)) {
				places[table+"."+column+"."+element] = true
			}
		}
	}

	addColumn := regexp.MustCompile(`(?i)ALTER\s+TABLE\s+(\w+)\s+ADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?(\w+)`)
	for _, match := range addColumn.FindAllStringSubmatch(ddl, -1) {
		places[match[1]+"."+match[2]] = true
	}

	return places
}

// checkField verifies that a schema has a place for one field of the model, or
// that it has none when the layout lists the field as unmodeled.
func checkField(t *testing.T, lay *layout, places map[string]bool, message, field string) {
	t.Helper()

	key := message + "." + field

	expected := make([]string, 0, len(lay.messages[message]))
	for _, home := range lay.messages[message] {
		expected = append(expected, home+"."+field)
	}

	if place, moved := lay.fields[key]; moved {
		expected = strings.Fields(place)
	}

	missing := slices.DeleteFunc(slices.Clone(expected), func(place string) bool { return places[place] })

	if reason, skipped := lay.unmodeled[key]; skipped {
		assert.Lenf(t, missing, len(expected),
			"%s now stores %s, which the test lists as unmodeled (%s): remove it from the layout's unmodeled list",
			lay.file, key, reason,
		)

		return
	}

	assert.Emptyf(t, missing,
		"%s has no place for the proto field %s: add it to the schema, or tell the layout in this test where it lives",
		lay.file, key,
	)
}

// checkLayout verifies that every entry of a layout names a field that still
// exists in the model, so that the layouts do not gather dead entries.
func checkLayout(t *testing.T, lay *layout) {
	t.Helper()

	known := modelFields()

	for _, key := range slices.Sorted(maps.Keys(lay.fields)) {
		assert.Containsf(t, known, key, "the layout of %s places %s, which is not a field of the model", lay.file, key)
	}

	for _, key := range slices.Sorted(maps.Keys(lay.unmodeled)) {
		assert.Containsf(t, known, key, "the layout of %s skips %s, which is not a field of the model", lay.file, key)
	}
}

// checkSchema verifies that one schema file has a place for each field of each
// message of the model.
func checkSchema(t *testing.T, lay *layout) {
	t.Helper()

	ddl, err := os.ReadFile(filepath.Join("sql", lay.file))
	require.NoError(t, err)

	places := parseSchema(string(ddl))

	checkLayout(t, lay)

	for _, msg := range modelMessages() {
		name := string(msg.Name())
		if !assert.Containsf(t, lay.messages, name,
			"the layout of %s has no place for the proto message %s", lay.file, name) {
			continue
		}

		fields := msg.Fields()
		for idx := range fields.Len() {
			checkField(t, lay, places, name, string(fields.Get(idx).Name()))
		}
	}
}

// TestSchemasCoverModel checks that every schema file has a place for each
// field of each message of the protobom model.
func TestSchemasCoverModel(t *testing.T) {
	t.Parallel()

	for _, lay := range layouts() {
		t.Run(lay.file, func(t *testing.T) {
			t.Parallel()
			checkSchema(t, &lay)
		})
	}
}

// readmeRow returns the code and name pairs of one row of an enum table, which
// holds one or more of them side by side. Header and separator rows have none.
func readmeRow(line string) map[int]string {
	pairs := map[int]string{}

	cells := strings.Split(strings.Trim(line, "|"), "|")
	for idx := 0; idx+1 < len(cells); idx += 2 {
		if code, err := strconv.Atoi(strings.TrimSpace(cells[idx])); err == nil {
			pairs[code] = strings.TrimSpace(cells[idx+1])
		}
	}

	return pairs
}

// readmeEnums returns the enum tables of the README: for each enum, named as
// in its heading, the documented value names by code.
func readmeEnums(readme string) map[string]map[int]string {
	heading := regexp.MustCompile("^### `([^`]+)`")
	enums := map[string]map[int]string{}
	current := ""

	for line := range strings.SplitSeq(readme, "\n") {
		if match := heading.FindStringSubmatch(line); match != nil {
			current = match[1]
			enums[current] = map[int]string{}

			continue
		}

		if current != "" && strings.HasPrefix(line, "|") {
			maps.Copy(enums[current], readmeRow(line))
		}
	}

	return enums
}

// TestReadmeEnumTables checks that the enum reference of the README lists
// every enum of the model with exactly the codes and names the proto declares.
func TestReadmeEnumTables(t *testing.T) {
	t.Parallel()

	readme, err := os.ReadFile(filepath.Join("sql", "README.md"))
	require.NoError(t, err)

	documented := readmeEnums(string(readme))

	for _, enum := range modelEnums() {
		name := strings.TrimPrefix(string(enum.FullName()), string(modelFile().Package())+".")
		declared := map[int]string{}

		values := enum.Values()
		for idx := range values.Len() {
			declared[int(values.Get(idx).Number())] = string(values.Get(idx).Name())
		}

		assert.Equalf(t, declared, documented[name],
			"the enum table of %s in sql/README.md does not match the proto", name)
	}
}
