# Third-party code

Charter is licensed under the GNU Affero General Public License v3.0 (`AGPL-3.0-only`, `LICENSE`), except `ee/`, see `LICENSING.md`. Some source code in this repository comes
from other open projects; it keeps its own license, listed here.

| Code | Where | From | License |
|---|---|---|---|
| UI components of the free tier of Arc UI: button, badge, checkbox, dialog, dropdown menu, empty state, input, JSON viewer, popover, resizable panels, segmented control, select, skeleton, switch, tabs, textarea, toast stack, toggle group, tooltip, and their helpers | `web/src/components/arc/` | Arc UI, https://uiarc.dev, Copyright (c) 2026 Elia Kuratli | MIT, full text in `web/src/components/arc/LICENSE` |

Changes made to that code: design tokens read under an `--arc-` prefix (`web/src/components/arc/tokens.css`), and the edits noted in the files themselves.

Libraries Charter depends on (Go modules in `go.mod`, npm packages in `web/package.json`) are not copied into the repository: each comes with its own license in its package.

Ideas taken from other projects, without their code, are not listed here.
