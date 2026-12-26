To install the library, use the following command:

```shell
go get github.com/go-api-libs/notion/pkg/notion
```

The client reads the integration's token from `NOTION_API_TOKEN`, or takes it with `notion.WithBearer`. The calls that
create and revoke tokens for a public integration need its client ID and secret instead, from `NOTION_API_USERNAME` and
`NOTION_API_PASSWORD` or with `notion.WithBasic`.

### Example 1: Retrieve a Page

```go
package main

import (
	"context"
	"fmt"
	"uuid"

	"github.com/go-api-libs/notion/pkg/notion"
)

func main() {
	c, err := notion.NewClient()
	if err != nil {
		panic(err)
	}

	page, err := c.RetrieveAPage(context.Background(), uuid.MustParse("96245c8f-1784-44a4-82ad-1941127c3ec3"), nil)
	if err != nil {
		panic(err)
	}

	if page.Page != nil {
		fmt.Println(page.Page.Title())
	}
}
```

### Example 2: Iterate over a Page's Blocks

```go
package main

import (
	"context"
	"fmt"
	"uuid"

	"github.com/go-api-libs/notion/pkg/notion"
)

func main() {
	c, err := notion.NewClient()
	if err != nil {
		panic(err)
	}

	for block, err := range c.GetBlockChildrenAll(context.Background(), uuid.MustParse("96245c8f-1784-44a4-82ad-1941127c3ec3"), nil) {
		if err != nil {
			panic(err)
		}

		if block.Block != nil {
			fmt.Println(block.Block.Type)
		}
	}
}
```

### Example 3: The Entries of a Database View

[`examples/view-entries`](examples/view-entries/main.go) prints a database's entries filtered and sorted like one of
its views: it reads the view once, then passes its filter and sorts to a query of the data source it shows.
