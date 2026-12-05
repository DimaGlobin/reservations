# Reservations metrics

| Metric | Type / unit | Attributes | Meaning |
|---|---|---|---|
| `reservations.created` | Counter, `{reservation}` | `reservations.resource.type` (`room`, `table`, `hotel_room`) | Successfully created reservations |
| `reservations.conflicts` | Counter, `{conflict}` | `reservations.resource.type` | Attempts rejected because the slot is occupied |
| `reservations.cancelled` | Counter, `{reservation}` | `reservations.resource.type`, `reservations.cancel.reason` (`user`) | Cancelled reservations |
| `reservations.lead_time` | Histogram, `h` | `reservations.resource.type` | Time from reservation to its start |
| `reservations.ready` | Gauge, unitless (`0`/`1`) | none | Latest database readiness probe result |

Prometheus exports counters with `_total`; example queries:

```promql
sum by (reservations_resource_type) (rate(reservations_created_total[5m]))
sum by (reservations_resource_type) (rate(reservations_conflicts_total[5m]))
sum by (reservations_resource_type, reservations_cancel_reason) (rate(reservations_cancelled_total[5m]))
histogram_quantile(0.95, sum by (le, reservations_resource_type) (rate(reservations_lead_time_bucket[5m])))
reservations_ready
```

Never add customer identifiers, reservation IDs, or other unbounded values as metric attributes.
