- **Lists page by page**: calls that list something have one that ends in `All`, such as `GetBlockChildrenAll`, which
  fetches the next page as the loop gets there.
- **Text without the markup**: `Page.Title` and `RichTexts.PlainText`.
- **A view's entries**: `Filter.Flatten` makes a view's filter one that a query takes, which may nest less deep.
- **Errors**: an error Notion answers with is a `*notion.Error`, with its code, status and additional data.
- **A fake for tests**: package `notiontest` starts a server that answers as your test says, and a client that calls it.
