---
type: ticket
id: DEMO-003
project: demo
title: "Экспорт: добавить заголовки"
status: done
priority: high
assignee: null
requires_evidence: false
labels: [export, csv]
depends_on:
  - DEMO-001
related_adrs:
  - ADR-002
created_at: 2026-12-25T12:00:00Z
updated_at: 2026-12-25T17:25:00Z
---

## Критерии приёмки

- [x] В первой строке CSV есть имена столбцов.

## Worklog

### 2026-12-25T17:20:00Z | actor: qa | run: export-1

Проверены заголовки в `report.csv`.
