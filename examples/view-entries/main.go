// Command view-entries prints the entries of a Notion database as one of its views shows them: filtered and sorted
// like the view.
//
// It reads the view once, for its data source, filter and sorts, and then needs one request per 100 entries each time
// it fetches them. Run it with NOTION_API_TOKEN set to an integration's token that can read the database.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"uuid"

	"github.com/go-api-libs/notion/pkg/notion"
)

// viewID is the view of "My Child Database" on the example page,
// https://app.notion.com/p/fae-tools/Example-Page-96245c8f178444a482ad1941127c3ec3.
var viewID = uuid.MustParse("89c5d75e-05fb-4135-b038-13b2d2378fc0")

func main() {
	ctx := context.Background()

	c, err := notion.NewClient() // reads NOTION_API_TOKEN
	if err != nil {
		log.Fatal(err)
	}

	dataSourceID, query, err := queryOfView(ctx, c, viewID)
	if err != nil {
		log.Fatal(err)
	}

	// each time the entries are needed. Notion returns only each entry's title, which is all this prints: pass
	// &notion.PostDatabaseQueryParams{FilterProperties: names} instead of nil for other properties, the title among
	// them, as a query returns only the properties it names.
	for result, err := range c.PostDatabaseQueryAll(ctx, dataSourceID, nil, query) {
		if err != nil {
			log.Fatal(err)
		}

		if page := result.Page(); page != nil {
			fmt.Println(page.ID, page.Title())
		}
	}
}

// queryOfView returns the data source the view shows, and the query of it that filters and sorts its entries like
// the view. It stays the same until the view's filter or sorts are edited, so read it once: Notion evaluates relative
// dates such as "today" with each query.
func queryOfView(ctx context.Context, c *notion.Client, id uuid.UUID) (uuid.UUID, notion.PostDatabaseQuery, error) {
	v, err := c.RetrieveAView(ctx, id)
	if err != nil {
		return uuid.Nil(), notion.PostDatabaseQuery{}, err
	}

	view := v.DataSourceView
	if view == nil {
		return uuid.Nil(), notion.PostDatabaseQuery{}, errors.New("no access to the view")
	}

	// a view may nest its filter deeper than a query allows
	query := notion.PostDatabaseQuery{Filter: view.Filter.Flatten(), Sorts: view.Sorts}

	return view.DataSourceID, query, nil
}
