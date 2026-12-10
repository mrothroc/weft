# Example Plugin Guide

This plugin demonstrates a non-SDLC workflow using weft's platform primitives.

## Workflow

Items flow through 3 states: `queued → processing → done`.

- **queued**: Item created, awaiting input validation
- **processing**: Input validated, work in progress
- **done**: Processing complete (terminal)

Failed items return to `queued` for retry.

## Gate

The `validate_input` gate runs before the `queued → processing` transition. It checks that the item has required fields (name, type) and valid data.

## Entities

- **items**: The work items being processed (name, type, status, data)
- **results**: Output from processing (item_id, output, metrics)
