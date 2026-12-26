// Command fetch rebuilds api/openapi.json from the upstream specification copied into api/, fills in types, formats
// and examples from api/interactions.json, and generates the client in pkg/notion from it. go generate runs it.
package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/MarkRosemaker/cassette"
	"github.com/MarkRosemaker/errpath"
	"github.com/MarkRosemaker/openapi"
	codegen "github.com/MarkRosemaker/openapi-codegen"
	compress "github.com/MarkRosemaker/openapi-compress"
	edit "github.com/MarkRosemaker/openapi-edit"
	enrich "github.com/MarkRosemaker/openapi-enrich"
	flatten "github.com/MarkRosemaker/openapi-flatten"
	"github.com/ettle/strcase"
	"golang.org/x/sync/errgroup"
)

const (
	pathOpenAPI     = "api/openapi.json"
	schemaRefPrefix = "#/components/schemas/"
)

var isClaudeCode = os.Getenv("CLAUDECODE") != ""

func main() {
	eg := errgroup.Group{}

	ctx := context.Background()
	eg.Go(func() error { return fetchLLMs(ctx) })
	eg.Go(func() error { return persistOpenAPI(ctx) })

	if err := eg.Wait(); err != nil {
		log.Fatal(err)
	}

	doc, err := fixOpenAPI()
	if err != nil {
		log.Fatal(err)
	}

	if err := generateCode(doc); err != nil {
		log.Fatal(err)
	}
}

func fetchLLMs(ctx context.Context) error {
	if isClaudeCode {
		return nil
	}

	rc, err := download(ctx, "https://developers.notion.com/llms.txt")
	if err != nil {
		return err
	}
	defer rc.Close()

	b, err := io.ReadAll(rc)
	if err != nil {
		return err
	}

	return os.WriteFile("api/llms.txt", b, 0o644)
}

// download is the body of what url answers a GET with, which must be 200 OK.
func download(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	rsp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}

	if rsp.StatusCode != http.StatusOK {
		rsp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", url, rsp.Status)
	}

	return rsp.Body, nil
}

func readOfficial(ctx context.Context) (io.ReadCloser, error) {
	if isClaudeCode {
		return os.Open("api/openapi-official.json")
	}

	return download(ctx, "https://developers.notion.com/openapi.json")
}

func fetchOpenAPI(ctx context.Context) (*openapi.Document, error) {
	rc, err := readOfficial(ctx)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	return openapi.LoadFromReader(rc)
}

func persistOpenAPI(ctx context.Context) error {
	doc, err := fetchOpenAPI(ctx)
	if err != nil {
		return err
	}

	var w io.Writer

	f, err := os.Create(pathOpenAPI)
	if err != nil {
		return err
	}
	defer f.Close()

	if isClaudeCode {
		w = f
	} else {
		f2, err := os.Create("api/openapi-official.json")
		if err != nil {
			return err
		}
		defer f2.Close()

		w = io.MultiWriter(f, f2)
	}

	return doc.WriteJSON(w)
}

// shortNames names what has no better name than its position in a union or allOf, or one too long for what it is,
// short and as Notion calls it: by the prefix the names hold, for the schemas within it too, as
// DateFilterOperator for MeetingNotesPropertyFilterFilterOneOf2Operator. A name in exactNames is renamed
// whole and goes before a prefix. An entry that names no schema fails the run.
var shortNames = map[string]string{
	"AgentListResultOneOf0":        "CustomAgent",
	"AgentListResultsItemNotionAi": "NotionAIAgent",

	"AgentListResultOneOf0CreatedBy": "AgentCreator", // the user or bot that created it

	"CreateACommentAllOf0OneOf0": "PageComment",
	"CreateACommentAllOf0OneOf1": "PageMarkdownComment",
	"CreateACommentAllOf0OneOf2": "DiscussionComment",
	"CreateACommentAllOf0OneOf3": "DiscussionMarkdownComment",
	"CreateACommentAllOf0":       "NewComment",
	"UpdateACommentAllOf0":       "CommentUpdate",
	"UpdatePageMarkdownAllOf0":   "MarkdownEdit",

	"CreateMeetingNoteAllOf0OneOf0": "MeetingNoteInPage",
	"CreateMeetingNoteAllOf0Source": "MeetingNoteFromBlock",
	"CreateMeetingNoteAllOf0":       "MeetingNoteSource",
	"CreateMeetingNoteOkOneOf0":     "MeetingNoteBlock",

	"MeetingNotesPropertyFilterFilterString": "TextFilter",
	"MeetingNotesPropertyFilterFilterPerson": "PersonFilter",
	"MeetingNotesPropertyFilterFilterOneOf2": "DateFilter",
	"MeetingNotesPropertyFilterFilterOneOf3": "DateRangeFilter",

	"MeetingNotesPropertyFilterFilterOneOf3ValueOneOf2": "DateRangeFilterRelative",
	"QueryMeetingNotesFilterFilterOneOf1":               "FilterGroup",

	"SyncMetadataHealthAnyOf":            "SyncHealth", // what the failing and the healthy share
	"DataSourceSyncMetadataHealthPaused": "SyncHealthPaused",

	"RollupPropertyConfigurationRollupAllOfOneOf":   "RollupByNames",
	"RollupPropertyConfigurationRollupAllOf0OneOf1": "RollupByRelationID",
	"RollupPropertyConfigurationRollupAllOf0OneOf2": "RollupByRollupID",
	"RollupPropertyConfigurationRollupAllOf0OneOf3": "RollupByIDs",

	"UpdateABlockAnyOf31":                    "BlockTrashUpdate",
	"UpdateADataSourcePropertiesValueOneOf0": "PropertyUpdate",
	"UpdateADataSourcePropertiesValueName":   "PropertyRename",
	"UpdateAgentStatus2":                     "AgentStatusUpdate", // beside the UpdateAgentStatus it sets
	"UpdateCustomBlockDefinitionOkOneOf0":    "PartialCustomBlockDefinition",
	"UpdateSessionMessage":                   "SessionMessage",
	"UpdateSessionOneOf1":                    "SessionAnswer",
	"UpdateSessionOneOf2":                    "SessionContinuation",
}

// exactNames are the names of shortNames whose schema alone is renamed, as their prefix starts the names of others.
var exactNames = map[string]string{
	"SyncMetadataHealthAnyOf":  "SyncHealthFailing",
	"SyncMetadataHealthAnyOf2": "SyncHealthOK",

	// what flatten names after the property that holds it, which says what the value is compared to or used for
	"DoesNotEqual":         "VerificationStatus", // merged with the status a verification filter takes
	"MultiSelect":          "SelectOptions",      // a select's options, which a multi-select's are too
	"DatabaseType":         "CreateDatabaseType", // the types a database can be created as
	"DatabaseDatabaseType": "DatabaseType",

	// what a property value, a filter or an owner holds, named after it, where saying the word once would name what
	// holds it
	"AgentListResultOneOf0AgentType":                                     "CustomAgentType",
	"AgentPropertyFilterStatusStatus":                                    "AgentStatusIn",
	"BotInfoResponseOwnerUserUser":                                       "BotOwnerUser",
	"CreateACommentDisplayNameCustomCustom":                              "CustomDisplayName",
	"CreateATokenOkAnyOf0OwnerUserUser":                                  "TokenOwnerUser",
	"CreateATokenOkAnyOf0OwnerUserUserPersonPerson":                      "PersonEmail",
	"IconPageIconIcon":                                                   "Noticon",
	"MeetingNotesPropertyFilterFilter":                                   "MeetingNotesCondition",
	"MeetingNotesPropertyFilterFilterOperatorOperator":                   "EmptyOperator", // is_empty or is_not_empty
	"PagePropertiesValuePlacePlace":                                      "Place",
	"PagePropertiesValueSelectSelect":                                    "OptionRef", // a select's or status's option, by id or name
	"PagePropertiesValueVerificationVerification":                        "VerificationValue",
	"PropertyFilterVerificationVerification":                             "VerificationFilter",
	"propertyItemPropertyItemListResponse":                               "PropertyItemList",
	"RelationPropertyConfigurationRelationAllOfDualPropertyDualProperty": "DualPropertyRequest",
	"SessionEventListResultsItemSessionStatusStatus":                     "SessionEventStatus",

	// the token answers, an authorization code's or refresh token's and a token exchange's, both with an owner, and
	// the token exchange's request, named as the other grants are
	"AuthorizationCodeOrRefreshTokenOwner":                      "CreateATokenOkOwner",
	"CreateATokenAnyOfOwnerUser":                                "CreateATokenOkOwnerUser",
	"CreateATokenAnyOfOwnerUserPerson":                          "CreateATokenOkOwnerUserPerson",
	"CreateATokenAnyOfOwnerWorkspace":                           "CreateATokenOwnerWorkspace",
	"CreateATokenOkUrn:ietf:params:oauth:tokenType:accessToken": "TokenExchange",
	"CreateATokenUrn:ietf:params:oauth:grantType:tokenExchange": "CreateATokenTokenExchange",

	// upstream's responses, whose names differ from the requests fetch builds only in case, as PageIconResponse holds
	"contentWithRichTextColorAndIcon": "ContentWithRichTextColorAndIconResponse",
	"customEmojiPageIcon":             "CustomEmojiPageIconResponse",
	"externalPageIcon":                "ExternalPageIconResponse",
}

// sharedContents are the contents two block types share, by the schema they share, which each block type gets a
// copy of, named after it, by the property that holds it: a paragraph is no callout, though it has the same shape.
var sharedContents = map[string]map[string]string{
	"ContentWithRichTextColorAndIconResponse": {"paragraph": "Paragraph", "callout": "Callout"},
	"BlockObjectCalloutCallout":               {"paragraph": "ParagraphRequest", "callout": "CalloutRequest"},
}

// blockContents names what a block of one type holds after the type, as Notion does: Code for what a response's code
// block holds, CodeRequest for what a request's does, where the two differ, and CodeUpdate for what updates it. What
// a schema holds follows its new name. An entry that names no schema fails the run. Where flatten already names what
// a block holds after its type, as ToDo for to_do, it needs none.
var blockContents = map[string]string{
	"CodeBlockCode":             "Code",
	"TemplateBlockTemplate":     "Template",
	"LinkToPageBlockLinkToPage": "LinkToPage",

	"BlockObjectCodeCode":                       "CodeRequest",
	"BlockObjectEmbedEmbed":                     "Embed",
	"BlockObjectToDoToDo":                       "ToDoRequest",
	"BlockObjectTemplateTemplate":               "TemplateRequest",
	"BlockObjectLinkToPageLinkToPage":           "LinkToPageRequest",
	"BlockObjectTableOfContentsTableOfContents": "TableOfContentsRequest",
	"BlockObjectSyncedBlockSyncedBlock":         "SyncedBlockRequest",

	// what a request block's child holds, and what that child's child, which holds none, does
	"BlockObjectWithSingleLevelOfChildrenSyncedBlockSyncedBlock": "SyncedBlockChild",
	"BlockObjectWithSingleLevelOfChildrenTemplateTemplate":       "TemplateChild",
	"BlockObjectWithSingleLevelOfChildrenToDoToDo":               "ToDoChild",
	"BlockObjectRequestWithoutChildrenToDoToDo":                  "ToDoGrandchild",

	"UpdateABlockCodeCode":               "CodeUpdate",
	"UpdateABlockColumnColumn":           "ColumnUpdate",
	"UpdateABlockEmbedEmbed":             "EmbedUpdate",
	"UpdateABlockSyncedBlockSyncedBlock": "SyncedBlockUpdate",
	"UpdateABlockTableTable":             "TableUpdate",
	"UpdateABlockToDoToDo":               "ToDoUpdate",
}

// nameBlockContents gives each block type of sharedContents a copy of what it shares, with a Go name of its own so
// that compress keeps the copies apart, and renames as blockContents says.
func nameBlockContents(doc *openapi.Document) error {
	for _, shared := range slices.Sorted(maps.Keys(sharedContents)) {
		s, ok := doc.Components.Schemas[shared]
		if !ok {
			return componentErr(shared, errors.New("not found: fix sharedContents"))
		}

		names := sharedContents[shared]
		copies := map[string]*openapi.Schema{}

		for _, prop := range slices.Sorted(maps.Keys(names)) {
			c := new(openapi.Schema)
			c.Replace(s)
			c.Properties = maps.Clone(s.Properties)

			ext, err := json.Marshal(map[string]string{"x-go-name": names[prop]})
			if err != nil {
				return err
			}

			c.Extensions = ext
			doc.Components.Schemas.Set(names[prop], c)
			copies[prop] = c
		}

		var errs []error

		edit.WalkSchemas(doc, func(o *openapi.Schema) {
			for prop, p := range o.Properties.ByIndex() {
				if p.Ref == nil || p.Ref.Identifier != schemaRefPrefix+shared {
					continue
				}

				if _, ok := copies[prop]; !ok {
					errs = append(errs, fmt.Errorf("%s holds %s as %q, which sharedContents gives no name", o.Title, shared, prop))
					continue
				}

				ref := edit.SchemaRef(doc, names[prop])
				ref.Description = p.Description
				p.Replace(ref)
			}
		})

		if err := errors.Join(errs...); err != nil {
			return err
		}

		delete(doc.Components.Schemas, shared)
	}

	prefixes := slices.SortedFunc(maps.Keys(blockContents), func(a, b string) int { return len(b) - len(a) })
	unused := maps.Clone(blockContents)

	return errors.Join(edit.RenameSchemasFunc(doc, func(n string) string {
		for _, prefix := range prefixes {
			if rest, ok := strings.CutPrefix(n, prefix); ok && (rest == "" || unicode.IsUpper(rune(rest[0]))) {
				delete(unused, prefix)
				return blockContents[prefix] + rest
			}
		}

		return n
	}), func() error {
		if len(unused) > 0 {
			return fmt.Errorf("blockContents names schemas the specification no longer has: %s",
				strings.Join(slices.Sorted(maps.Keys(unused)), ", "))
		}

		return nil
	}())
}

// shortenNames renames the component schemas as shortNames and exactNames say, then drops ObjectResponse or Response
// from a name, as User for userObjectResponse, and a word said twice in a row, as BlockObjectToDo for
// BlockObjectToDoToDo, where the name without it is no other schema's. A response that the request of the same name
// differs from keeps its suffix, as BoardViewConfigResponse beside BoardViewConfig: there it tells the two apart.
func shortenNames(doc *openapi.Document) error {
	unused := map[string]bool{}
	for k := range shortNames {
		unused[k] = true
	}

	for k := range exactNames {
		unused[k] = true
	}

	prefixes := slices.SortedFunc(maps.Keys(shortNames), func(a, b string) int { return len(b) - len(a) })

	byTable := func(n string) string {
		if to, ok := exactNames[n]; ok {
			delete(unused, n)
			return to
		}

		for _, prefix := range prefixes {
			if rest, ok := strings.CutPrefix(n, prefix); ok {
				delete(unused, prefix)
				return shortNames[prefix] + rest
			}
		}

		return n
	}

	names := slices.Collect(maps.Keys(doc.Components.Schemas))
	slices.Sort(names)

	taken := map[string]bool{} // by Go name, as codegen writes it
	for _, n := range names {
		taken[strcase.ToGoPascal(byTable(n))] = true
	}

	to := map[string]string{}
	claim := func(n, short string) bool {
		if taken[short] {
			return false
		}

		taken[short] = true
		to[n] = short

		return true
	}

	for _, n := range names {
		if t := byTable(n); t != n {
			to[n] = t
			continue
		}

		for _, suffix := range []string{"ObjectResponse", "Response"} {
			if before, ok := strings.CutSuffix(n, suffix); ok && before != "" && claim(n, strcase.ToGoPascal(before)) {
				break
			}
		}

		if _, ok := to[n]; !ok {
			if short := withoutRepeats(strcase.ToGoPascal(n)); short != strcase.ToGoPascal(n) {
				claim(n, short)
			}
		}
	}

	// flatten named what a schema holds after it, as BotInfoResponseOwner, which follows its new name, as BotInfoOwner
	renamed := slices.SortedFunc(maps.Keys(to), func(a, b string) int { return len(b) - len(a) })
	for _, n := range names {
		if _, ok := to[n]; ok {
			continue
		}

		goName := strcase.ToGoPascal(n)
		for _, parent := range renamed {
			rest, ok := strings.CutPrefix(goName, strcase.ToGoPascal(parent))
			if ok && rest != "" && unicode.IsUpper(rune(rest[0])) {
				claim(n, withoutRepeats(strcase.ToGoPascal(to[parent])+rest))
				break
			}
		}
	}

	if err := edit.RenameSchemas(doc, to); err != nil {
		return err
	}

	// codegen would number a second schema of the same Go name, as it did contentWithRichTextColorAndIcon2
	byGoName := map[string]string{}
	for n := range doc.Components.Schemas.ByIndex() {
		if other, ok := byGoName[strcase.ToGoPascal(n)]; ok {
			return fmt.Errorf("%s and %s would have the same Go name: name one in shortNames or exactNames", other, n)
		}

		byGoName[strcase.ToGoPascal(n)] = n
	}

	if len(unused) > 0 {
		gone := slices.Sorted(maps.Keys(unused))
		for i, n := range gone {
			if now := likelyNow(n, names); now != "" {
				gone[i] += " (now " + now + "?)"
			}
		}

		return fmt.Errorf("shortNames or exactNames name schemas the specification no longer has: %s",
			strings.Join(gone, ", "))
	}

	return nil
}

// likelyNow is what of names the schema flatten named old most likely is named now: the one that ends in most of
// the same words, as a schema keeps the words of what holds it below where upstream renamed something, at least
// two of them; "" for none, or for several alike.
func likelyNow(old string, names []string) string {
	words := reWord.FindAllString(old, -1)

	best, most, tie := "", 1, false
	for _, n := range names {
		if n == old {
			continue
		}

		w := reWord.FindAllString(n, -1)

		same := 0
		for same < len(words) && same < len(w) && words[len(words)-1-same] == w[len(w)-1-same] {
			same++
		}

		switch {
		case same > most:
			best, most, tie = n, same, false
		case same == most:
			tie = true
		}
	}

	if tie {
		return ""
	}

	return best
}

// reWord matches a word of a Go name, as To, Do and URL.
var reWord = regexp.MustCompile(`[A-Z]+[a-z0-9]*|[a-z0-9]+`)

// withoutRepeats is the Go name with every run of words said twice in a row said once, as BlockObjectToDo for
// BlockObjectToDoToDo.
func withoutRepeats(name string) string {
	words := reWord.FindAllString(name, -1)

	for k := len(words) / 2; k >= 1; k-- {
		for i := 0; i+2*k <= len(words); i++ {
			if slices.Equal(words[i:i+k], words[i+k:i+2*k]) {
				words = slices.Delete(words, i+k, i+2*k)
				i--
			}
		}
	}

	return strings.Join(words, "")
}

func stripSuffixes(doc *openapi.Document) error {
	return edit.RenameSchemasFunc(doc, func(n string) string {
		if before, ok := strings.CutSuffix(n, "Request"); ok {
			return strcase.ToGoPascal(before)
		}

		return n
	})
}

// consolidateErrors replaces the schemas whose names start with any of prefixes, each an allOf of the common error and
// a code and status, with one schema called name that allows every code and status they did. Its code refers to a
// schema of its own, called codeName.
func consolidateErrors(doc *openapi.Document, prefixes []string, name, common, codeName string) error {
	var names []string

	for n := range doc.Components.Schemas.ByIndex() {
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(n, p) }) {
			names = append(names, n)
		}
	}

	if len(names) == 0 {
		return fmt.Errorf("no schemas start with any of %q", prefixes)
	}

	if _, ok := doc.Components.Schemas[common]; !ok {
		return fmt.Errorf("schema %q not found", common)
	}

	codes, statuses := &jsonSet{}, &jsonSet{}

	for _, n := range names {
		if err := collectError(doc.Components.Schemas[n], common, codes, statuses); err != nil {
			return componentErr(n, err)
		}
	}

	codeSchema := &openapi.Schema{Type: openapi.TypeString, Enum: codes.values}
	doc.Components.Schemas.Set(codeName, codeSchema)

	// set one by one, since a map literal leaves their order to chance
	props := openapi.Schemas{}
	props.Set("code", edit.SchemaRef(doc, codeName))
	props.Set("status", &openapi.Schema{Type: openapi.TypeInteger, Enum: statuses.values})

	first := names[0]
	doc.Components.Schemas[first].Replace(&openapi.Schema{AllOf: openapi.SchemaList{
		edit.SchemaRef(doc, common),
		{Type: openapi.TypeObject, Properties: props, Required: []string{"code", "status"}},
	}})

	redirect := map[string]string{}
	for _, n := range names[1:] {
		redirect[n] = first
	}

	if err := edit.RedirectSchemas(doc, redirect); err != nil {
		return fmt.Errorf("redirecting schemas: %w", err)
	}

	if err := edit.RenameSchema(doc, first, name); err != nil {
		return fmt.Errorf("renaming %s to %s: %w", first, name, err)
	}

	return nil
}

// collectError adds the codes and statuses s allows to codes and statuses, failing on anything it would not keep.
func collectError(s *openapi.Schema, common string, codes, statuses *jsonSet) error {
	if len(s.OneOf) > 0 {
		for i, alt := range s.OneOf {
			if err := collectError(alt, common, codes, statuses); err != nil {
				return &errpath.ErrField{Field: "oneOf", Err: &errpath.ErrIndex{Index: i, Err: err}}
			}
		}

		return nil
	}

	if len(s.AllOf) != 2 || s.AllOf[0].Ref == nil || s.AllOf[0].Ref.Identifier != schemaRefPrefix+common {
		return &errpath.ErrField{Field: "allOf", Err: fmt.Errorf("want %s and one schema", common)}
	}

	for prop, p := range s.AllOf[1].Properties.ByIndex() {
		switch prop {
		case "code":
			codes.add(p)
		case "status":
			statuses.add(p)
		case "additional_data": // a narrower shape of what the common error already allows
		default:
			return &errpath.ErrField{Field: "allOf", Err: &errpath.ErrIndex{Index: 1, Err: &errpath.ErrField{
				Field: "properties", Err: &errpath.ErrKey{Key: prop, Err: errors.New("unexpected property")},
			}}}
		}
	}

	return nil
}

// pinVersion narrows the versions s lists to the one every recording was made with, so the client sends it with
// every request instead of asking for one: a later version changes what requests and responses mean, so the client
// moves to it when the recordings do, as testing records them. It fails if the recordings disagree, or if s no
// longer lists their version.
func pinVersion(s *openapi.Schema) error {
	ias, err := cassette.InteractionsReadFile("api/interactions.json")
	if err != nil {
		return err
	}

	versions := map[string]bool{}
	for _, ia := range ias {
		if ia.Response.StatusCode != 0 { // the placeholder for the next interaction to record is yet to be made
			versions[ia.Request.Headers.Get("Notion-Version")] = true
		}
	}

	if len(versions) != 1 {
		return fmt.Errorf("the recordings were made with Notion-Versions %q, want one",
			slices.Sorted(maps.Keys(versions)))
	}

	version := slices.Collect(maps.Keys(versions))[0]

	pinned, err := json.Marshal(version)
	if err != nil {
		return err
	}

	if !slices.ContainsFunc(s.Enum, func(v jsontext.Value) bool { return string(v) == string(pinned) }) {
		return &errpath.ErrField{Field: "enum", Err: fmt.Errorf("%s, of the recordings, is no longer listed", version)}
	}

	s.Enum = []jsontext.Value{pinned}

	return nil
}

// nameEnum gives s's enum values the Go names names, which must match them one for one. It fails if s already has
// extensions, so a change upstream that adds some is noticed instead of overwritten.
// See https://github.com/oapi-codegen/oapi-codegen/blob/main/docs/extensions.md#x-enum-varnames--x-enumnames.
func nameEnum(s *openapi.Schema, names ...string) error {
	if len(s.Enum) != len(names) {
		return &errpath.ErrField{Field: "enum", Err: fmt.Errorf("has %d values, want %d", len(s.Enum), len(names))}
	}

	if len(s.Extensions) > 0 {
		return fmt.Errorf("already has extensions: %s", s.Extensions)
	}

	ext, err := json.Marshal(map[string][]string{"x-enum-varnames": names})
	if err != nil {
		return err
	}

	s.Extensions = ext

	return nil
}

// propertyErr reports err as one of the property prop of the component schema name.
func propertyErr(name, prop string, err error) error {
	return componentErr(name, &errpath.ErrField{Field: "properties", Err: &errpath.ErrKey{Key: prop, Err: err}})
}

// componentErr reports err as one of the component schema name.
func componentErr(name string, err error) error {
	return &errpath.ErrField{Field: "components", Err: &errpath.ErrField{
		Field: "schemas", Err: &errpath.ErrKey{Key: name, Err: err},
	}}
}

// namePartialUnions names each union of an object and its partial form, which responses spell out inline and flatten
// would name after the operation, or which the official spec names after where it is used, such as PageOrPartial for
// a page or the partial page Notion returns in its place. It is an anyOf, since an object matches its partial form too.
func namePartialUnions(doc *openapi.Document) error {
	var partials []string

	for name := range doc.Components.Schemas.ByIndex() {
		if strings.HasPrefix(name, "partial") && strings.HasSuffix(name, "ObjectResponse") {
			partials = append(partials, name)
		}
	}

	for _, name := range partials {
		ref := schemaRefPrefix + name
		union := strcase.ToGoPascal(strings.TrimSuffix(strings.TrimPrefix(name, "partial"), "ObjectResponse")) + "OrPartial"

		isUnion := func(s *openapi.Schema) bool {
			alts := alternatives(s)

			return len(alts) == 2 && alts[0].Ref != nil && alts[1].Ref != nil &&
				(alts[0].Ref.Identifier == ref || alts[1].Ref.Identifier == ref)
		}

		if err := edit.ExtractSchema(doc, union, isUnion); err != nil && !errors.Is(err, edit.ErrNoMatch) {
			return fmt.Errorf("naming the union with %s: %w", name, err)
		}

		// the official spec names some of them itself, such as userValueResponse
		var named []string

		for n, s := range doc.Components.Schemas.ByIndex() {
			if n != union && isUnion(s) {
				named = append(named, n)
			}
		}

		if _, ok := doc.Components.Schemas[union]; !ok && len(named) > 0 {
			if err := edit.RenameSchema(doc, named[0], union); err != nil {
				return err
			}

			named = named[1:]
		}

		for _, n := range named {
			if err := edit.RedirectSchema(doc, n, union, ""); err != nil {
				return err
			}
		}

		u, ok := doc.Components.Schemas[union]
		if !ok {
			continue
		}

		// some say oneOf, but an object matches its partial form too
		u.AnyOf, u.OneOf = alternatives(u), nil
	}

	return nil
}

// nameBranches moves each inline branch of a union into the component schemas, under its parent's
// name and what tells it apart from the other branches -- see [telling].
// flatten would name it after its title, which other unions' branches share, or its position, which says nothing.
func nameBranches(doc *openapi.Document) {
	for name, s := range doc.Components.Schemas.ByIndex() {
		nameBranchesIn(doc, s, name)
	}

	for s, name := range bodies(doc) {
		nameBranchesIn(doc, s, name)
	}
}

// bodies yields the schema of each request and response body, with the name flatten gives it.
func bodies(doc *openapi.Document) iter.Seq2[*openapi.Schema, string] {
	return func(yield func(*openapi.Schema, string) bool) {
		inContent := func(c openapi.Content, name string) bool {
			for _, mt := range c {
				if mt.Schema != nil && !yield(mt.Schema, strcase.ToGoPascal(cmp.Or(mt.Schema.Title, name))) {
					return false
				}
			}

			return true
		}

		for _, p := range doc.Paths.ByIndex() {
			for _, op := range p.Operations {
				if op.RequestBody != nil && op.RequestBody.Value != nil &&
					!inContent(op.RequestBody.Value.Content, op.OperationID) {
					return
				}

				for code, rsp := range op.Responses.ByIndex() {
					if rsp.Value != nil &&
						!inContent(rsp.Value.Content, op.OperationID+" "+cmp.Or(code.StatusText(), string(code))) {
						return
					}
				}
			}
		}
	}
}

// nameLists names each list Notion responds with after what it lists, such as BlockList, and gives it the request_id
// Notion sends with every response. Lists of the same are then one schema.
func nameLists(doc *openapi.Document) {
	for s := range bodies(doc) {
		object, _ := constString(s.Properties["object"])
		of, ok := constString(s.Properties["type"])
		if object != "list" || !ok || s.Ref != nil {
			continue
		}

		if _, ok := s.Properties["request_id"]; !ok {
			s.Properties.Set("request_id", requestID())
		}

		name := strcase.ToGoPascal(of) + "List"
		if same, ok := doc.Components.Schemas[name]; ok && equalJSON(same, s) {
			s.Replace(edit.SchemaRef(doc, name))
		} else {
			moveToComponents(doc, s, name)
		}
	}
}

// dropBodyTitles drops the title of each schema an operation sends or answers with, written in place, so that
// flatten names it after its operation, which upstream cannot change without changing the API, and so does not
// rename it, and every schema it holds, when upstream titles it: as it titled the token a refresh answers with
// "Authorization code or refresh token", and the list of users "User".
func dropBodyTitles(doc *openapi.Document) {
	drop := func(c openapi.Content) {
		for _, mt := range c.ByIndex() {
			if mt != nil && mt.Schema != nil && mt.Schema.Ref == nil {
				mt.Schema.Title = ""
			}
		}
	}

	for _, item := range doc.Paths.ByIndex() {
		for _, op := range item.Operations {
			if op.RequestBody != nil && op.RequestBody.Value != nil {
				drop(op.RequestBody.Value.Content)
			}

			for _, r := range op.Responses.ByIndex() {
				if r != nil && r.Value != nil {
					drop(r.Value.Content)
				}
			}
		}
	}
}

// nameObjects names each object Notion responds with after what it is, such as Session. Of the bodies that are the
// same object, the one with the most properties takes the name, as the others are partial forms of it.
func nameObjects(doc *openapi.Document) {
	fullest := map[string]*openapi.Schema{}

	for s := range bodies(doc) {
		object, ok := constString(s.Properties["object"])
		if !ok || object == "list" || s.Ref != nil {
			continue
		}

		if f, ok := fullest[object]; !ok || len(s.Properties) > len(f.Properties) {
			fullest[object] = s
		}
	}

	for _, object := range slices.Sorted(maps.Keys(fullest)) {
		moveToComponents(doc, fullest[object], strcase.ToGoPascal(object))
	}
}

// setResults makes the results of a search or a query of a data source a list of PageOrDataSource.
func setResults(doc *openapi.Document) error {
	const list, item = "PageOrDataSourceList", "PageOrDataSource"

	if err := edit.RenameSchema(doc, "pageOrDataSourceListResponse", list); err != nil {
		return err
	}

	s, ok := doc.Components.Schemas[list]
	if !ok {
		return componentErr(list, errors.New("not found"))
	}

	results, ok := s.Properties["results"]
	if !ok {
		return propertyErr(list, "results", errors.New("not found"))
	}

	if _, ok := doc.Components.Schemas[item]; !ok {
		if results.Items == nil {
			return propertyErr(list, "results", errors.New("lists no items"))
		}

		moveToComponents(doc, results.Items, item)
	}

	results.Replace(&openapi.Schema{Type: openapi.TypeArray, Items: edit.SchemaRef(doc, item)})

	return nil
}

// typeCursors types each cursor of a list as Notion gives it: a UUID for a search and for each list whose start_cursor
// is a query parameter, as the blocks within a block, and a QueryCursor, "s:" and two UUIDs, for a query of a data
// source. Search and query share their results upstream, so the search's become a list of their own, SearchList, and
// the query's QueryList. The templates of a data source, which their list calls so, are named as its items.
func typeCursors(doc *openapi.Document) error {
	const (
		queryPath    = "/v1/data_sources/{data_source_id}/query"
		searchPath   = "/v1/search"
		childrenPath = "/v1/blocks/{block_id}/children"
	)

	doc.Components.Schemas.Set("QueryCursor", &openapi.Schema{
		Type:        openapi.TypeString,
		Description: "Where a query of a data source goes on: \"s:\" and two UUIDs, unlike the cursor of any other list.",
	})

	body, err := queryBody(doc)
	if err != nil {
		return err
	}

	if body = resolved(body); body.Properties["start_cursor"] == nil {
		return fmt.Errorf("POST %s takes no start_cursor", queryPath)
	}

	body.Properties.Set("start_cursor", edit.SchemaRef(doc, "QueryCursor"))

	query, err := answer(doc, queryPath, http.MethodPost)
	if err != nil {
		return err
	}

	search, err := answer(doc, searchPath, http.MethodPost)
	if err != nil {
		return err
	}

	const shared = "PageOrDataSourceList"

	list, ok := doc.Components.Schemas[shared]
	if !ok || query.Ref == nil || search.Ref == nil {
		return componentErr(shared, errors.New("not what the query and the search answer with"))
	}

	searchList := *list
	searchList.Properties = maps.Clone(list.Properties)
	doc.Components.Schemas.Set("SearchList", &searchList)
	search.Replace(edit.SchemaRef(doc, "SearchList"))

	if err := edit.RenameSchema(doc, shared, "QueryList"); err != nil {
		return err
	}

	lists := map[string]*openapi.Schema{"QueryList": doc.Components.Schemas["QueryList"], "SearchList": &searchList}

	// a list whose start_cursor is a query parameter, which is a UUID, gives the cursor of its next page as one
	for path, item := range doc.Paths.ByIndex() {
		for method, op := range item.Operations {
			if !slices.ContainsFunc(op.Parameters, func(p *openapi.ParameterRef) bool {
				return p.Value != nil && p.Value.Name == "start_cursor" && p.Value.In == openapi.ParameterLocationQuery
			}) {
				continue
			}

			a, err := answer(doc, string(path), method)
			if err != nil {
				return err
			}

			if s := resolved(a); s.Properties["next_cursor"] != nil {
				lists[method+" "+string(path)] = s
			}
		}
	}

	if lists[http.MethodGet+" "+childrenPath] == nil {
		return fmt.Errorf("GET %s answers with no cursor of its next page", childrenPath)
	}

	for name, s := range lists {
		cursor := "ID"
		if name == "QueryList" {
			cursor = "QueryCursor"
		}

		if s.Properties["next_cursor"] == nil {
			return propertyErr(name, "next_cursor", errors.New("not found"))
		}

		s.Properties.Set("next_cursor", &openapi.Schema{
			OneOf: openapi.SchemaList{edit.SchemaRef(doc, cursor), {Type: openapi.TypeNull}},
		})
	}

	// a data source's templates are its list's items, which no other list calls so
	templates, ok := doc.Paths["/v1/data_sources/{data_source_id}/templates"]
	if !ok || templates.Get == nil {
		return errors.New("GET /v1/data_sources/{data_source_id}/templates not found")
	}

	templates.Get.Extensions = jsontext.Value(`{"x-pagination":{"items":"templates"}}`)

	return nil
}

// answer is the schema of the JSON a successful call of the operation answers with.
func answer(doc *openapi.Document, path, method string) (*openapi.Schema, error) {
	item, ok := doc.Paths[openapi.Path(path)]
	if !ok {
		return nil, fmt.Errorf("no path %s", path)
	}

	for m, op := range item.Operations {
		if m != method {
			continue
		}

		for code, rsp := range op.Responses.ByIndex() {
			if code.IsSuccess() && rsp.Value != nil {
				if mt, ok := rsp.Value.Content["application/json"]; ok && mt.Schema != nil {
					return mt.Schema, nil
				}
			}
		}
	}

	return nil, fmt.Errorf("%s %s answers with no JSON", method, path)
}

// resolved is the schema s refers to, or s.
func resolved(s *openapi.Schema) *openapi.Schema {
	if s.Ref != nil && s.Ref.Value != nil {
		return s.Ref.Value
	}

	return s
}

// markdownV2 leaves out of the client what Notion-Version 2026-12-01 rejects, as its upgrade guide asks of a client
// still on 2026-03-11 too, so that it works the same on both: markdown_version is always v2, Notion-flavored
// Markdown, instead of v1, enhanced markdown; Update page markdown has no replace_content_range, for update_content;
// and insert_content has no after, for a position anchored at a block. It fails on a specification that no longer
// holds what it removes. See https://developers.notion.com/guides/get-started/upgrade-guide-2026-12-01.
func markdownV2(doc *openapi.Document) error {
	v1, v2 := jsontext.Value(`"v1"`), jsontext.Value(`"v2"`)

	onlyV2 := func(s *openapi.Schema) error {
		if len(s.Enum) != 2 || string(s.Enum[0]) != string(v1) || string(s.Enum[1]) != string(v2) {
			return fmt.Errorf("markdown_version: enum is %s, want v1 and v2", s.Enum)
		}

		s.Enum = []jsontext.Value{v2}

		return nil
	}

	var errs []error

	versions := 0

	edit.WalkSchemas(doc, func(s *openapi.Schema) {
		if v, ok := s.Properties["markdown_version"]; ok {
			versions++

			errs = append(errs, onlyV2(v))
		}
	})

	for _, path := range doc.Paths {
		for _, op := range path.Operations {
			for _, p := range op.Parameters {
				if p.Value != nil && p.Value.Name == "markdown_version" {
					versions++

					errs = append(errs, onlyV2(p.Value.Schema))
				}
			}
		}
	}

	if versions == 0 {
		errs = append(errs, errors.New("no markdown_version found"))
	}

	if err := errors.Join(errs...); err != nil {
		return err
	}

	op := doc.Paths["/v1/pages/{page_id}/markdown"].Patch
	if op == nil || op.RequestBody == nil || op.RequestBody.Value == nil {
		return errors.New("PATCH /v1/pages/{page_id}/markdown: no request body")
	}

	body := op.RequestBody.Value.Content["application/json"]
	if body == nil || body.Schema == nil || len(body.Schema.AllOf) != 2 {
		return errors.New("PATCH /v1/pages/{page_id}/markdown: want a body of all of two schemas")
	}

	edits := &body.Schema.AllOf[1].OneOf
	n := len(*edits)

	*edits = slices.DeleteFunc(*edits, func(e *openapi.Schema) bool {
		_, ok := e.Properties["replace_content_range"]
		return ok
	})

	if len(*edits) != n-1 {
		return errors.New("PATCH /v1/pages/{page_id}/markdown: no replace_content_range found")
	}

	for _, e := range *edits {
		if insert, ok := e.Properties["insert_content"]; ok {
			if _, ok := insert.Properties["after"]; !ok {
				return errors.New("PATCH /v1/pages/{page_id}/markdown: insert_content has no after")
			}

			delete(insert.Properties, "after")

			return nil
		}
	}

	return errors.New("PATCH /v1/pages/{page_id}/markdown: no insert_content found")
}

// parameterDescriptions describes, by method and path and then by name, the parameters upstream describes neither in
// themselves nor in their schema, from Notion's API reference and from what the recordings show. An entry that names
// no parameter, or one upstream describes, fails the run.
var parameterDescriptions = map[string]map[string]string{
	"GET /v1/users": {
		"start_cursor": "If supplied, this endpoint will return a page of results starting after the cursor provided.",
		"page_size":    "The number of users to return per page.",
	},
	"PATCH /v1/pages/{page_id}": {"page_id": "The ID of the page to update."},
	"GET /v1/pages/{page_id}/properties/{property_id}": {
		"start_cursor": "If supplied, this endpoint will return a page of results starting after the cursor provided.",
		"page_size":    "The number of property items to return per page.",
	},
	"GET /v1/blocks/{block_id}":    {"block_id": "The ID of the block to retrieve."},
	"DELETE /v1/blocks/{block_id}": {"block_id": "The ID of the block to delete."},
	"PATCH /v1/blocks/{block_id}":  {"block_id": "The ID of the block to update."},
	"GET /v1/blocks/{block_id}/children": {
		"block_id":     "The ID of the block or page whose children to retrieve.",
		"start_cursor": "If supplied, this endpoint will return a page of results starting after the cursor provided.",
		"page_size":    "The number of blocks to return per page.",
	},
	"PATCH /v1/blocks/{block_id}/children":         {"block_id": "The ID of the block or page to append the children to."},
	"POST /v1/data_sources/{data_source_id}/query": {"data_source_id": "ID of a Notion data source."},
	"GET /v1/ai/plugins/{id}":                      {"id": "The ID of the plugin, as listing the plugins gives it."},
}

// describeParameters gives each parameter of an operation the description upstream gives its schema, or else the one
// parameterDescriptions does.
func describeParameters(doc *openapi.Document) error {
	unused := map[string]bool{}

	for op, names := range parameterDescriptions {
		for name := range names {
			unused[op+" "+name] = true
		}
	}

	for path, item := range doc.Paths.ByIndex() {
		for method, op := range item.Operations {
			for _, p := range op.Parameters {
				if p.Value == nil {
					continue
				}

				if p.Value.Schema != nil {
					p.Value.Description = cmp.Or(p.Value.Description, p.Value.Schema.Description)
				}

				key := method + " " + string(path)
				if d, ok := parameterDescriptions[key][p.Value.Name]; ok && p.Value.Description == "" {
					delete(unused, key+" "+p.Value.Name)

					p.Value.Description = d
				}
			}
		}
	}

	if len(unused) > 0 {
		return fmt.Errorf("parameterDescriptions describes parameters the specification no longer has or now describes: %s",
			strings.Join(slices.Sorted(maps.Keys(unused)), ", "))
	}

	return nil
}

// overlapAlternatives makes an anyOf of each oneOf whose alternatives are objects of the same properties, which differ
// only in those they require: an option by its name and one by its ID, of which one with both is either, as Notion
// takes an option renamed by its ID. A oneOf of them would refuse what both match. One that finds none fails the run.
func overlapAlternatives(doc *openapi.Document) error {
	found := 0

	edit.WalkSchemas(doc, func(s *openapi.Schema) {
		if len(s.OneOf) < 2 {
			return
		}

		first := s.OneOf[0]
		for _, alt := range s.OneOf {
			if alt.Type != openapi.TypeObject || len(alt.Properties) == 0 || len(alt.Properties) != len(first.Properties) {
				return
			}

			for name, p := range alt.Properties {
				if q, ok := first.Properties[name]; !ok || !equalJSON(p, q) {
					return
				}
			}
		}

		s.AnyOf, s.OneOf = s.OneOf, nil
		found++
	})

	if found == 0 {
		return errors.New("no oneOf of alternatives that overlap")
	}

	return nil
}

// requestID is the schema of the request_id Notion sends with every response.
func requestID() *openapi.Schema {
	return &openapi.Schema{Type: openapi.TypeString, Format: openapi.FormatUUID}
}

// equalJSON reports whether a and b are written the same.
func equalJSON(a, b *openapi.Schema) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)

	return errA == nil && errB == nil && string(ja) == string(jb)
}

// nameBranchesIn is nameBranches for s, the schema flatten would name name, and what it holds.
func nameBranchesIn(doc *openapi.Document, s *openapi.Schema, name string) {
	if s == nil || s.Ref != nil {
		return
	}

	s.OneOf, s.AnyOf = spliceUnions(s.OneOf, true), spliceUnions(s.AnyOf, false)
	hoistParts(s)

	for _, union := range []struct {
		alts openapi.SchemaList
		kind string
	}{{s.OneOf, "OneOf"}, {s.AnyOf, "AnyOf"}} {
		for i, alt := range union.alts {
			branch := fmt.Sprintf("%s%s%d", name, union.kind, i)

			if v, ok := telling(union.alts, i); ok && alt.Type == openapi.TypeObject {
				if moved, n, ok := moveToComponents(doc, alt, strcase.ToGoPascal(name+" "+v)); ok {
					alt, branch = moved, n
				}
			}

			nameBranchesIn(doc, alt, branch)
		}
	}

	for i, part := range s.AllOf {
		// codegen folds an inline part into s, so what it holds is named as if s held it
		for prop, p := range part.Properties.ByIndex() {
			if p.Type == openapi.TypeObject || len(alternatives(p)) > 0 {
				moveToComponents(doc, p, strcase.ToGoPascal(name+" "+prop))
			}
		}

		nameBranchesIn(doc, part, fmt.Sprintf("%sAllOf%d", name, i))
	}

	for prop, p := range s.Properties.ByIndex() {
		nameBranchesIn(doc, p, strcase.ToGoPascal(name+" "+strings.ReplaceAll(prop, "/", " ")))
	}

	nameBranchesIn(doc, s.Items, name+"Item")

	if s.AdditionalProperties != nil {
		nameBranchesIn(doc, s.AdditionalProperties.Schema, name+"Value")
	}
}

// moveToComponents moves s, if inline, into the component schemas as name, if free, leaving a reference to it in its
// place, and returns the moved schema.
func moveToComponents(doc *openapi.Document, s *openapi.Schema, name string) (*openapi.Schema, string, bool) {
	if s.Ref != nil || doc.Components.Schemas[name] != nil {
		return nil, "", false
	}

	moved := new(openapi.Schema)
	moved.Replace(s)
	doc.Components.Schemas.Set(name, moved)
	s.Replace(edit.SchemaRef(doc, name))

	return moved, name, true
}

// hoistParts moves the properties of each inline part of s's allOf that is only an object with properties onto s
// itself, which allows the same values, so that they are named after s rather than after the part's position.
func hoistParts(s *openapi.Schema) {
	s.AllOf = slices.DeleteFunc(s.AllOf, func(part *openapi.Schema) bool {
		if part.Ref != nil || part.Type != openapi.TypeObject || len(part.Properties) == 0 ||
			len(alternatives(part)) > 0 || len(part.AllOf) > 0 || part.AdditionalProperties != nil {
			return false
		}

		for prop := range part.Properties {
			if _, ok := s.Properties[prop]; ok {
				return false
			}
		}

		if s.Properties == nil {
			s.Properties = openapi.Schemas{}
		}

		for prop, p := range part.Properties.ByIndex() {
			s.Properties.Set(prop, p)
		}

		s.Type, s.Required = openapi.TypeObject, append(s.Required, part.Required...)

		return true
	})
}

// spliceUnions lists, instead of each inline alternative in alts that is only a union of the same kind, that union's
// alternatives, which allows the same values.
func spliceUnions(alts openapi.SchemaList, oneOf bool) openapi.SchemaList {
	var spliced openapi.SchemaList

	for _, alt := range alts {
		inner := alt.AnyOf
		if oneOf {
			inner = alt.OneOf
		}

		if alt.Ref == nil && len(inner) > 0 && onlyUnion(alt) {
			spliced = append(spliced, spliceUnions(inner, oneOf)...)
		} else {
			spliced = append(spliced, alt)
		}
	}

	return spliced
}

// onlyUnion reports whether s says nothing besides its oneOf or anyOf and a description.
func onlyUnion(s *openapi.Schema) bool {
	c := *s
	c.OneOf, c.AnyOf, c.Description = nil, nil, ""

	b, err := json.Marshal(&c)

	return err == nil && string(b) == "{}"
}

// telling is what tells the branch alts[i] of a union apart from the others: a value it fixes a member to and no
// other branch does, the member type's first, or else the one member it requires.
func telling(alts openapi.SchemaList, i int) (string, bool) {
	s := alts[i]

	props := []string{"type"}
	for prop := range s.Properties.ByIndex() {
		props = append(props, prop)
	}

	for _, prop := range props {
		if v, ok := constString(s.Properties[prop]); ok && !slices.ContainsFunc(alts, func(other *openapi.Schema) bool {
			w, ok := constString(deref(other).Properties[prop])
			return other != s && ok && w == v
		}) {
			return v, true
		}
	}

	if len(s.Required) == 1 {
		return s.Required[0], true
	}

	// an enum whose values all begin alike, as string_is and string_contains, unlike those of every other alternative
	for _, prop := range props {
		if v := enumPrefix(s.Properties[prop]); v != "" && !slices.ContainsFunc(alts, func(other *openapi.Schema) bool {
			return other != s && enumPrefix(deref(other).Properties[prop]) == v
		}) {
			return v, true
		}
	}

	return "", false
}

// enumPrefix is the words, joined by underscores, that every value of p's string enum of two or more begins with, as
// string of string_is and string_contains, or "" if they share none.
func enumPrefix(p *openapi.Schema) string {
	if p == nil || len(deref(p).Enum) < 2 {
		return ""
	}

	var prefix []string

	for i, e := range deref(p).Enum {
		var v string
		if json.Unmarshal(e, &v) != nil {
			return ""
		}

		words := strings.Split(v, "_")
		if i == 0 {
			prefix = words
			continue
		}

		n := 0
		for n < len(prefix) && n < len(words) && prefix[n] == words[n] {
			n++
		}

		prefix = prefix[:n]
	}

	return strings.Join(prefix, "_")
}

// constString is the string p fixes its value to, if it does, as its const or the one value of its enum.
func constString(p *openapi.Schema) (string, bool) {
	if p == nil {
		return "", false
	}

	c := p.Const
	if len(p.Enum) == 1 {
		c = p.Enum[0]
	}

	var v string

	return v, json.Unmarshal(c, &v) == nil
}

// deref is the schema s stands for: the one it refers to, if it is a reference.
func deref(s *openapi.Schema) *openapi.Schema {
	if s.Ref != nil && s.Ref.Value != nil {
		return s.Ref.Value
	}

	return s
}

// variants are the names of the component schemas the union name lists.
func variants(doc *openapi.Document, name string) ([]string, error) {
	s, ok := doc.Components.Schemas[name]
	if !ok {
		return nil, componentErr(name, errors.New("not found"))
	}

	var names []string

	for _, alt := range alternatives(s) {
		if alt.Ref == nil || !strings.HasPrefix(alt.Ref.Identifier, schemaRefPrefix) {
			return nil, componentErr(name, errors.New("lists a variant that is not a component"))
		}

		names = append(names, strings.TrimPrefix(alt.Ref.Identifier, schemaRefPrefix))
	}

	return names, nil
}

// alternatives are s's oneOf, or else its anyOf.
func alternatives(s *openapi.Schema) openapi.SchemaList {
	if len(s.OneOf) > 0 {
		return s.OneOf
	}

	return s.AnyOf
}

// addRequestID adds the request_id Notion returns on every top-level object, but the official spec leaves out, to the
// schemas names.
func addRequestID(doc *openapi.Document, names ...string) error {
	for _, n := range names {
		s, ok := doc.Components.Schemas[n]
		if !ok {
			return componentErr(n, errors.New("not found"))
		}

		if _, ok := s.Properties["request_id"]; ok {
			return propertyErr(n, "request_id", errors.New("already there"))
		}

		s.Properties.Set("request_id", requestID())
	}

	return nil
}

// dateProps are the properties Notion declares as dates but takes and sends as a date or a date-time: "an ISO 8601
// date, with optional time".
var dateProps = []struct {
	schema string
	props  []string
}{
	{"Date", []string{"start", "end"}},
	{"dateResponse", []string{"start", "end"}},
}

// allowDateTimes makes the dateProps a DateOrDateTime. It fails unless each of them is, or is one of, a string with
// the date format, so a change upstream is noticed.
func allowDateTimes(doc *openapi.Document) error {
	const name = "DateOrDateTime"

	doc.Components.Schemas.Set(name, &openapi.Schema{
		Description: "An ISO 8601 date, with an optional time.",
		AnyOf: openapi.SchemaList{
			{Type: openapi.TypeString, Format: openapi.FormatDate},
			{Type: openapi.TypeString, Format: openapi.FormatDateTime},
		},
	})

	for _, d := range dateProps {
		s, ok := doc.Components.Schemas[d.schema]
		if !ok {
			return componentErr(d.schema, errors.New("not found"))
		}

		for _, prop := range d.props {
			p, ok := s.Properties[prop]
			if !ok {
				return propertyErr(d.schema, prop, errors.New("not found"))
			}

			found := false

			for _, alt := range append(openapi.SchemaList{p}, p.OneOf...) {
				if alt.Type == openapi.TypeString && alt.Format == openapi.FormatDate {
					ref := edit.SchemaRef(doc, name)
					ref.Description = alt.Description
					alt.Replace(ref)

					found = true
				}
			}

			if !found {
				return propertyErr(d.schema, prop, errors.New("is not a date"))
			}
		}
	}

	return nil
}

// jsonSet holds the distinct values of a const or enum, in the order first seen.
type jsonSet struct {
	seen   map[string]bool
	values []jsontext.Value
}

func (s *jsonSet) add(p *openapi.Schema) {
	if s.seen == nil {
		s.seen = map[string]bool{}
	}

	vals := p.Enum
	if p.Const != nil {
		vals = append(vals, p.Const)
	}

	for _, v := range vals {
		if !s.seen[string(v)] {
			s.seen[string(v)] = true
			s.values = append(s.values, v)
		}
	}
}

// addForm adds to the union a form for the kind, made from its form model for the kind like: the same members but
// for the type, which is the kind, and like's member, which is member under the kind's name. It is named as model is,
// after the kind.
func addForm(doc *openapi.Document, union, model, like, kind string, member *openapi.Schema) error {
	alts, err := unionForms(doc, union)
	if err != nil {
		return err
	}

	m, ok := doc.Components.Schemas[model]
	if !ok {
		return componentErr(model, errors.New("not found"))
	}

	if _, ok := m.Properties[like]; !ok {
		return propertyErr(model, like, errors.New("not found"))
	}

	name := strings.Replace(model, strcase.ToCamel(like), strcase.ToCamel(kind), 1)
	if _, ok := doc.Components.Schemas[name]; ok {
		return componentErr(name, errors.New("already exists"))
	}

	props := openapi.Schemas{}

	for prop, p := range m.Properties.ByIndex() {
		switch prop {
		case "type":
			props.Set(prop, &openapi.Schema{Type: openapi.TypeString, Const: jsontext.Value(strconv.Quote(kind))})
		case like:
			props.Set(kind, member)
		default:
			props.Set(prop, p)
		}
	}

	required := slices.Clone(m.Required)
	if i := slices.Index(required, like); i >= 0 {
		required[i] = kind
	}

	doc.Components.Schemas.Set(name, &openapi.Schema{
		Title: strcase.ToCase(kind, strcase.TitleCase, ' '), Type: openapi.TypeObject,
		Properties: props, Required: required, AdditionalProperties: m.AdditionalProperties,
	})

	*alts = append(*alts, edit.SchemaRef(doc, name))

	return nil
}

// addPropertyKinds adds the kinds of property Notion has but the official spec does not list, made from those of
// last_edited_time.
func addPropertyKinds(doc *openapi.Document) error {
	nullableDateTime := func() *openapi.Schema {
		return &openapi.Schema{
			OneOf: openapi.SchemaList{{Type: openapi.TypeString, Format: openapi.FormatDateTime}, {Type: openapi.TypeNull}},
		}
	}

	for _, f := range []struct {
		union, model, kind string
		member             *openapi.Schema
	}{
		{"PropertyConfig", "lastEditedTimeDatabasePropertyConfigResponse", "place", edit.SchemaRef(doc, "emptyObject")},
		{"PropertyConfig", "lastEditedTimeDatabasePropertyConfigResponse", "last_visited_time", edit.SchemaRef(doc, "emptyObject")},
		{"simplePropertyValueResponse", "lastEditedTimeSimplePropertyValueResponse", "last_visited_time", nullableDateTime()},
		{"propertyItemObjectResponse", "lastEditedTimePropertyItemObjectResponse", "last_visited_time", nullableDateTime()},
	} {
		if err := addForm(doc, f.union, f.model, "last_edited_time", f.kind, f.member); err != nil {
			return err
		}
	}

	return nil
}

// unionForms are the forms of the union name: its oneOf, or that of the part of its allOf that has one.
func unionForms(doc *openapi.Document, name string) (*openapi.SchemaList, error) {
	s, ok := doc.Components.Schemas[name]
	if !ok {
		return nil, componentErr(name, errors.New("not found"))
	}

	switch {
	case len(s.OneOf) > 0:
		return &s.OneOf, nil
	case len(s.AnyOf) > 0:
		return &s.AnyOf, nil
	}

	for _, part := range s.AllOf {
		if len(part.OneOf) > 0 {
			return &part.OneOf, nil
		}
	}

	return nil, componentErr(name, errors.New("is no union"))
}

// extractArrayOf names every array of the component item, which the official spec spells out inline each time.
func extractArrayOf(doc *openapi.Document, name, item string) error {
	if err := edit.ExtractSchema(doc, name, func(s *openapi.Schema) bool {
		return s.Type == openapi.TypeArray && s.Items != nil && s.Items.Ref != nil &&
			s.Items.Ref.Identifier == schemaRefPrefix+item
	}); err != nil {
		return fmt.Errorf("naming the arrays of %s: %w", item, err)
	}

	return nil
}

// nameSorts makes the sorts of a data source's entries one Sort, whether a view's, read or written, or a query's.
func nameSorts(doc *openapi.Document) error {
	if err := edit.RenameSchemas(doc, map[string]string{
		"viewSortResponse":      "Sort",
		"propertySortResponse":  "PropertySort",
		"timestampSortResponse": "TimestampSort",
		"ViewPropertySorts":     "PropertySorts",
	}); err != nil {
		return fmt.Errorf("renaming sorts: %w", err)
	}

	// a view's sorts are written as they are read: its update allows property sorts only
	if err := edit.RedirectSchemas(doc, map[string]string{
		"ViewSort":         "Sort",
		"ViewPropertySort": "PropertySort",
	}); err != nil {
		return fmt.Errorf("redirecting sorts: %w", err)
	}

	doc.Components.Schemas["Sort"].Description = "A sort of a data source's entries, by a property or a timestamp."

	query, err := queryBody(doc)
	if err != nil {
		return err
	}

	sorts, ok := query.Properties["sorts"]
	if !ok || sorts.Items == nil {
		return errors.New("the query of a data source has no sorts")
	}

	sorts.Items = edit.SchemaRef(doc, "Sort")

	if err := extractArrayOf(doc, "Sorts", "Sort"); err != nil {
		return err
	}

	return edit.RedirectSchemas(doc, map[string]string{"ViewSorts": "Sorts"})
}

// nameFilter makes the filters of a data source's entries one Filter, whether a view's, read or written, or a query's.
// It is recursive: a view's filter may nest deeper than the two levels the official spec spells out for a query's.
func nameFilter(doc *openapi.Document) error {
	if _, ok := doc.Components.Schemas["Filter"]; ok {
		return componentErr("Filter", errors.New("already exists"))
	}

	doc.Components.Schemas.Set("Filter", &openapi.Schema{
		Description: "A filter of a data source's entries: by a property or a timestamp, or by any or all of other filters.",
	})
	setFilterForms(doc)

	query, err := queryBody(doc)
	if err != nil {
		return err
	}

	if _, ok := query.Properties["filter"]; !ok {
		return errors.New("the query of a data source has no filter")
	}

	query.Properties.Set("filter", edit.SchemaRef(doc, "Filter"))

	if err := edit.RedirectSchemas(doc, map[string]string{
		"ViewFilter":         "Filter",
		"viewFilterResponse": "Filter",
	}); err != nil {
		return fmt.Errorf("redirecting filters: %w", err)
	}

	edit.RemoveUnreferenced(doc, "groupFilterOperatorArray", "propertyOrTimestampFilterArray", "propertyOrTimestampFilter")

	return nil
}

// setFilterForms sets what Filter may be: any or all of other filters, a property filter, or a timestamp filter.
func setFilterForms(doc *openapi.Document) {
	for _, c := range []struct{ name, op, description string }{
		{"FilterOr", "or", "The entries any of the filters allow."},
		{"FilterAnd", "and", "The entries all of the filters allow."},
	} {
		props := openapi.Schemas{}
		props.Set(c.op, &openapi.Schema{
			Description: c.description, Type: openapi.TypeArray, MaxItems: new(uint(100)), Items: edit.SchemaRef(doc, "Filter"),
		})

		doc.Components.Schemas.Set(c.name, &openapi.Schema{
			Type: openapi.TypeObject, Properties: props, Required: []string{c.op},
			AdditionalProperties: &openapi.AdditionalProperties{},
		})
	}

	doc.Components.Schemas["Filter"].OneOf = openapi.SchemaList{
		edit.SchemaRef(doc, "FilterOr"), edit.SchemaRef(doc, "FilterAnd"), edit.SchemaRef(doc, "propertyFilter"), edit.SchemaRef(doc, "timestampFilter"),
	}
}

// queryBody is the schema of the body of a data source's query.
func queryBody(doc *openapi.Document) (*openapi.Schema, error) {
	const path = "/v1/data_sources/{data_source_id}/query"

	item, ok := doc.Paths[path]
	if !ok || item.Post == nil || item.Post.RequestBody == nil || item.Post.RequestBody.Value == nil {
		return nil, fmt.Errorf("POST %s has no request body", path)
	}

	mt, ok := item.Post.RequestBody.Value.Content["application/json"]
	if !ok || mt.Schema == nil {
		return nil, fmt.Errorf("POST %s has no JSON request body", path)
	}

	return mt.Schema, nil
}

// binaryParts makes each part of a multipart body that Notion calls an object without properties what it is, a file
// of binary content, as the file an upload sends and the archive a skill's upload does: no part of a form can be an
// object. It fails where there is none, so that it goes once Notion describes them as files.
func binaryParts(doc *openapi.Document) error {
	found := false

	for _, p := range doc.Paths {
		for _, op := range p.Operations {
			if op.RequestBody == nil || op.RequestBody.Value == nil {
				continue
			}

			mt, ok := op.RequestBody.Value.Content["multipart/form-data"]
			if !ok || mt.Schema == nil {
				continue
			}

			for _, part := range mt.Schema.Properties {
				if part.Type == openapi.TypeObject && len(part.Properties) == 0 {
					part.Type, part.Format = openapi.TypeString, openapi.FormatBinary
					found = true
				}
			}
		}
	}

	if !found {
		return errors.New("no part of a multipart body is an object without properties any more")
	}

	return nil
}

func fixOpenAPI() (*openapi.Document, error) {
	doc, err := openapi.LoadFromFile(pathOpenAPI)
	if err != nil {
		return nil, err
	}

	if err := describeParameters(doc); err != nil {
		return nil, err
	}

	if err := overlapAlternatives(doc); err != nil {
		return nil, err
	}

	if err := markdownV2(doc); err != nil {
		return nil, err
	}

	if err := binaryParts(doc); err != nil {
		return nil, err
	}

	// fix UUIDs
	if s, ok := doc.Components.Schemas["idRequest"]; ok {
		s.Format = openapi.FormatUUID
	}

	edit.WalkSchemas(doc, func(s *openapi.Schema) {
		if len(s.Properties) == 0 {
			return
		}

		s, ok := s.Properties["data_source_id"]
		if !ok {
			return
		}

		if s.Type == openapi.TypeString {
			s.Format = openapi.FormatUUID
		} else if len(s.OneOf) > 0 && s.OneOf[0].Type == openapi.TypeString {
			s.OneOf[0].Format = openapi.FormatUUID
		}
	})

	for _, p := range doc.Paths.ByIndex() {
		for _, op := range p.Operations {
			for code, override := range map[openapi.StatusCode]string{ //nolint:exhaustive
				"200": "",
				"202": "",
				"400": "",
				"401": "",
				"403": "",
				"404": "",
				"406": "",
				"409": "",
				"429": "",
				"500": "",
				"503": "",
				"504": "",
				"529": "",
			} {
				rsp := op.Responses[code]
				if rsp == nil {
					continue
				}

				rsp.Value.Description = cmp.Or(
					rsp.Value.Description,
					override,
					code.StatusText(),
				)
			}

			for _, p := range op.Parameters {
				if p.Value.Name == "start_cursor" {
					p.Value.Schema.Format = openapi.FormatUUID
				}
			}
		}
	}

	if err := stripSuffixes(doc); err != nil {
		return nil, err
	}

	if err := consolidateErrors(doc, []string{"error_api_", "error_oauth_"},
		"Error", "publicApiCommonErrorResponse", "ErrorCode"); err != nil {
		return nil, err
	}

	version, ok := doc.Components.Parameters["notionVersion"]
	if !ok {
		return nil, errors.New("parameter notionVersion not found")
	}

	if err := pinVersion(version.Value.Schema); err != nil {
		return nil, &errpath.ErrField{Field: "components", Err: &errpath.ErrField{
			Field: "parameters", Err: &errpath.ErrKey{Key: "notionVersion", Err: &errpath.ErrField{Field: "schema", Err: err}},
		}}
	}

	if err := nameEnum(version.Value.Schema, "Current"); err != nil {
		return nil, &errpath.ErrField{Field: "components", Err: &errpath.ErrField{
			Field: "parameters", Err: &errpath.ErrKey{Key: "notionVersion", Err: &errpath.ErrField{Field: "schema", Err: err}},
		}}
	}

	// named before flatten, which gives a free name to the item of a list, as DataSource to an item of DataSources
	if err := edit.RenameSchemas(doc, map[string]string{
		"blockObjectResponse":             "Block",
		"dataSourceObjectResponse":        "DataSource",
		"databaseObjectResponse":          "Database",
		"databasePropertyConfigResponse":  "PropertyConfig",
		"pageObjectResponse":              "Page",
		"pagePropertyValueWithIdResponse": "PropertyValue",
		"richTextItemResponse":            "RichText",
	}); err != nil {
		return nil, fmt.Errorf("renaming schemas: %w", err)
	}

	if err := addPropertyKinds(doc); err != nil {
		return nil, err
	}

	if err := extractArrayOf(doc, "RichTexts", "RichText"); err != nil {
		return nil, err
	}

	if err := nameSorts(doc); err != nil {
		return nil, err
	}

	if err := nameFilter(doc); err != nil {
		return nil, err
	}

	blocks, err := variants(doc, "Block")
	if err != nil {
		return nil, err
	}

	// each block variant, so that they keep differing only in their type and its member
	if err := addRequestID(doc, append([]string{"Page", "Database", "Error"}, blocks...)...); err != nil {
		return nil, err
	}

	if err := namePartialUnions(doc); err != nil {
		return nil, err
	}

	nameLists(doc)

	if err := setResults(doc); err != nil {
		return nil, err
	}

	if err := typeCursors(doc); err != nil {
		return nil, err
	}

	dropBodyTitles(doc)
	nameObjects(doc)
	nameBranches(doc)

	if err := allowDateTimes(doc); err != nil {
		return nil, err
	}

	if err := applyPasses(doc); err != nil {
		return nil, err
	}

	if err := shortenNames(doc); err != nil {
		return nil, err
	}

	if err := nameBlockContents(doc); err != nil {
		return nil, err
	}

	if err := doc.ValidateStrict(); err != nil {
		return nil, fmt.Errorf("validating schema: %w", err)
	}

	if err := doc.WriteToFile(pathOpenAPI); err != nil {
		return nil, fmt.Errorf("writing to file: %w", err)
	}

	return doc, nil
}

// applyPasses runs, after the edits above, the passes the openapi-* commands would, in the order a spec goes through
// them, then sorts as they do.
func applyPasses(doc *openapi.Document) error {
	ias, err := cassette.InteractionsReadFile("api/interactions.json")
	if err != nil {
		return err
	}

	// the placeholder for the next interaction to record has no response
	ias = slices.DeleteFunc(ias, func(ia *cassette.Interaction) bool { return ia.Response.StatusCode == 0 })

	flattenDoc := func(d *openapi.Document) error { return flatten.Document(d, flatten.Config{MarkOrigin: true}) }

	for _, pass := range []struct {
		name string
		run  func(*openapi.Document) error
	}{
		{"enrich", func(d *openapi.Document) error { return enrich.Enrich(d, ias) }},
		{"flatten", flattenDoc},
		{"compress", func(d *openapi.Document) error { return compress.Document(d, compress.Config{}) }},
		{"flatten again", flattenDoc},
	} {
		if err := pass.run(doc); err != nil {
			return fmt.Errorf("%s: %w", pass.name, err)
		}
	}

	for _, path := range doc.Paths {
		for _, op := range path.Operations {
			op.Responses.Sort()
		}
	}

	doc.Components.SortMaps()

	return nil
}

func generateCode(doc *openapi.Document) error {
	ias, err := cassette.InteractionsReadFile("api/interactions.json")
	if err != nil {
		return err
	}

	ias = slices.DeleteFunc(ias, func(ia *cassette.Interaction) bool { return ia.Response.StatusCode == 0 })

	return codegen.Generate(codegen.Config{
		Interactions: ias,
		Spec:         doc,
		PackageName:  "notion",
		ImportPath:   "github.com/go-api-libs/notion/pkg/notion",
		OutputDir:    "pkg/notion",
		Debug:        true,
		Types:        true, Client: true, ClientTest: true, Fake: true,
	})
}
