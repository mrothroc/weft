# Example Workflow

## Item Processing

Create items and process them through the 3-state workflow:

1. Create an item: `items action=create name="My Item" type="batch"`
2. Input validation runs automatically (queued → processing)
3. When processing completes: `items action=complete id=<id>`
4. Check results: `results action=list item_id=<id>`

If validation fails, fix the item data and resubmit.
