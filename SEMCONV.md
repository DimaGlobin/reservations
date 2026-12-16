# Reservations metrics

| Metric | Type / unit | Attributes | Cardinality | Meaning |
|---|---|---|---|---|
| `reservations.created` | Counter, `{reservation}` | `reservations.resource.type` (`room`, `table`, `hotel_room`) | ≤ 3 (one series per resource type) | Successfully created reservations |
| `reservations.conflicts` | Counter, `{conflict}` | `reservations.resource.type` | ≤ 3 | Attempts rejected because the slot is occupied |
| `reservations.cancelled` | Counter, `{reservation}` | `reservations.resource.type`, `reservations.cancel.reason` (`user`) | ≤ 3 (`resource.type` × known reasons) | Cancelled reservations |
| `reservations.lead_time` | Histogram, `h` (explicit buckets 1, 6, 24, 72, 168, 720, 2160, 8760) | `reservations.resource.type` | ≤ 3 × (1 + 8 buckets) | Time from reservation to its start |
| `reservations.ready` | Gauge, unitless (`0`/`1`) | none | 1 | Latest database readiness probe result |

Prometheus exports counters with `_total`; example queries:

```promql
sum by (reservations_resource_type) (rate(reservations_created_total[5m]))
sum by (reservations_resource_type) (rate(reservations_conflicts_total[5m]))
sum by (reservations_resource_type, reservations_cancel_reason) (rate(reservations_cancelled_total[5m]))
histogram_quantile(0.95, sum by (le, reservations_resource_type) (rate(reservations_lead_time_hours_bucket[5m])))
reservations_ready
```

Never add customer identifiers, reservation IDs, or other unbounded values as metric attributes.
