---
name: dashboard-creator
description: Use before creating a dashboard or publishing data to one.
license: Apache-2.0
compatibility: opencode
metadata:
  source: bundled-defaults
  domain: core
---

# Dashboard creator

A dashboard shows values you have already computed. The gateway validates, stores and queries them,
but does not transform them, so compute categories, series values, funnel stages, Sankey links,
scatter coordinates, table cells and gauge values before publishing.

Dashboard tools need a connection to AgentZ. If the connection drops during a save, keep the input
and read the dashboard after reconnecting to see what changed. Local steps can continue.

## Sequence

1. Check `list_dashboards` for one that already serves the purpose, and pick an unused name for a
   new one.
2. Call `create_dashboard` with widgets in display order.
3. Call `get_dashboard` immediately before publishing and use the returned `data_revision` for each
   widget.
4. Call `publish_dashboard_data` once per widget update, with at most 100 records.
5. Use `query_dashboard` to inspect charts or read one table page.
6. To edit, call `update_dashboard` with the current dashboard `revision` and the complete ordered
   definition. Reordering and changing titles or widths preserves data. Removed or redefined widgets
   lose their records. Read the current definition before retrying a conflict.
7. Use `delete_dashboard` with the current `revision` only to remove the whole dashboard.
8. To keep it current, schedule publishing through the `workflow-scheduler` skill with a prompt that
   names the dashboard, each widget and how to compute its values.

## Widget contracts

- `line`, `area`, `step`: temporal only, with 1 to 5 series. Each record contains only `recorded_at`
  and `values`, with one number per series.
- `pie`: latest only, with exactly one series. Each record contains only `category` and one `values`
  entry.
- `bar`, `horizontal_grouped_bar`: temporal or latest, with 1 to 5 series. Each record contains
  `category` and one value per series.
- `funnel`, `horizontal_funnel`: latest only, with exactly one series. Publish uniquely named stages
  in display order with non-increasing values. Each record contains `category` and one non-negative
  value.
- `sankey`: latest only, with exactly one series. Each record contains `source`, `target`, and a
  positive `value`. Source/target pairs must be unique, and all links together must form an acyclic
  graph.
- `scatter`: temporal or latest, with 1 to 5 declared series and `axes` metadata for `x` and `y`.
  Each axis has a display `label` and optional `unit`. Each record contains `series` (the series
  index), `x`, `y`, and an optional `label`.
- `gauge`: latest only, with exactly one series, an increasing `minimum`/`maximum`, and up to five
  increasing thresholds within that range. Publish exactly one record containing one value.
- `table`: temporal or latest, with 1 to 12 columns and no series. Each record contains `cells`, one
  cell per declared column. A cell must contain exactly one matching key: `text`, `number`,
  `boolean`, or `datetime`.

Every widget declares `series`, `columns` and `thresholds` arrays, empty when unused. Only gauges
take a range and thresholds, and only scatter plots take `axes`. A series' `aggregation` says how
temporal values combine inside a time bucket the server picks. Records carry only the fields their
contract lists, because any other field is rejected.

## Layout

- Every widget has the same height. Use `full` width for dense tables and multi-series time charts,
  and `half` or `third` for gauges and compact categorical charts, so the layout varies.
- Keep titles short. Put units in series or column labels, and scatter units in `axes.x.unit` and
  `axes.y.unit`.

## Publishing

- Temporal publishing appends records at their `recorded_at`, which must fall within the 30-day
  retention window and no more than five minutes in the future.
- Latest publishing atomically replaces the widget's current snapshot.
