# Architecture

Nearly all of `pkg/notion` is generated. `go generate`, and so `make ready`,
runs `api/fetch.go`, which

1. fetches Notion's own specification to `api/openapi-official.json`, and its
   index of the documentation to `api/llms.txt`. Where `CLAUDECODE` is set, as
   in Claude Code's sandbox, which does not reach Notion, it takes the
   committed ones instead;
2. corrects what the specification gets wrong and names what it leaves
   without a good name, in `fixOpenAPI`. Most corrections fail the run once
   the specification no longer holds what they correct, so that none outlives
   its reason;
3. fills in types, formats and examples from the recorded calls in
   `api/interactions.json`, with openapi-enrich, then flattens and compresses
   the schemas;
4. writes the result to `api/openapi.json` and generates the client, the
   server, the fake and their tests from it with openapi-codegen.

So a wrong type or name is corrected in `api/fetch.go`, never in
`api/openapi.json` or a `*.gen.go` file. `TestGenerate` does all of it offline
and fails where what is committed differs.

The other files of `pkg/notion` are written by hand: what a specification
cannot say, such as `Page.Title` and `Filter.Flatten`.

## The recordings

`go run ./testing` records `api/interactions.json` anew from the example page,
with the token in `NOTION_API_KEY`. `docs/roadmap.md` says what that page does
not hold yet. The client sends the `Notion-Version` the recordings were made
with, so it moves to another version when they do.

## Files nothing reads

`api/openapi-manual.json` and `api/openapi-legacy.yaml` are older
specifications of the API, not the one Notion publishes.
