---
name: dashboard-creator
description: Use before creating dashboards or publishing dashboard data.
license: Apache-2.0
compatibility: opencode
metadata:
  source: bundled-defaults
  domain: core
---

# Dashboard Creator

Build the dashboard from values you have already computed. The gateway validates, stores, limits,
and queries data. It is not a transformation engine.

## Sequence

1. Call `list_dashboards` before choosing a name.
2. Finalize every widget definition before calling `create_dashboard`. Definitions are immutable.
3. Call `get_dashboard` immediately before publishing and use the returned `data_revision` for each
   widget.
4. Call `publish_dashboard_data` once per widget update, with at most 100 records.
5. If a definition is wrong or a widget reports invalid stored data, delete the dashboard, recreate
   it, and publish corrected data.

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
  Each axis has a display `label` and optional `unit`. Each record contains `series`, `x`, `y`, and
  an optional `label`.
- `gauge`: latest only, with exactly one series, an increasing `minimum`/`maximum`, and up to five
  increasing thresholds. Publish exactly one record containing one value.
- `table`: temporal or latest, with 1 to 12 columns and no series. Each record contains `cells`, one
  cell per declared column. A cell must contain exactly one matching key: `text`, `number`,
  `boolean`, or `datetime`.

Temporal `bar`, `horizontal_grouped_bar`, `scatter`, and `table` records also require `recorded_at`.
Latest records must omit it. Only gauges support thresholds. Use an empty `thresholds` array for
every other widget kind.

Use `sum`, `average`, `minimum`, `maximum`, `last`, or `count` to declare how temporal values
combine inside a server-selected time bucket.

## Layout

- Every widget has the same height in the UI.
- Choose `full`, `half`, or `third` width.
- Prefer a varied layout. Use full width for dense tables and multi-series time charts. Use half or
  third width for gauges and compact categorical charts.
- Keep titles short. Do not encode units or explanatory paragraphs into titles. Put units in series
  or column labels.
- Put scatter coordinate units in `axes.x.unit` and `axes.y.unit`.

## Data rules

- Dashboard, widget, series, and column names are lowercase DNS labels: letters, numbers, and
  internal hyphens only.
- `recorded_at` and `datetime` values are RFC 3339 timestamps. Offsets such as `+05:30` are valid.
- Temporal publishing appends records at their explicit `recorded_at` timestamps. Timestamps must be
  within the 30-day retention window and no more than five minutes in the future.
- Latest publishing atomically replaces that widget's current snapshot.
- Compute categories, series values, funnel stages, Sankey links, scatter coordinates, table cells,
  and gauge values before publishing.
- Publish small datasets inline. When records already exist on disk or would make the tool call
  large, pass `records: {"json_file":"path"}` without reading the file first. The file must contain
  a UTF-8 JSON array and must not exceed 8 MiB.
- Never send extra fields "just in case". Shape mismatches are rejected.
- Do not exceed five series, twelve table columns, one hundred records per publish, or the
  configured publish request-byte limit.
