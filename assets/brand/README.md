# Hireloop brand guide

![Hireloop banner](banner.png)

**Line:** Job applications, exact deadlines, and explicit review — nothing invented.

## Idea

Hireloop is a calm desk dossier for tracking a job search. Its visual system is pulled directly from the web app's own stylesheet (`apps/web/src/app/globals.css`): warm mineral paper, deep pine ink, hairline borders, burnt terracotta for action and deadlines, and muted sage/teal for verified state.

## Mark

- [mark.svg](mark.svg) — a pine-ink square (`#172722`) holding a clean geometric return loop (`#f4f5f2`) anchored by a terracotta deadline node (`#bf5837`).
- Used for the web app icon (`apps/web/src/app/icon.svg`), favicon, and documentation headers. Keep strokes flat with no gradients or drop shadows.

## Colour

| Role | Light | Dark | Use |
|---|---|---|---|
| Mineral paper | `#f4f5f2` | `#151b19` | Page canvas |
| Surface | `#ffffff` | `#202926` | Dossier cards and tables |
| Pine ink | `#172722` | `#edf3ef` | Primary copy, wordmark, primary actions |
| Muted sage | `#65736d` | `#a5b2ab` | Metadata, timestamps, secondary prose |
| Hairline | `#dfe5e1` | `#394640` | Borders and table rules |
| Terracotta | `#bf5837` | `#e28a68` | Eyebrows, deadline markers, active tabs |
| Verified teal | `#227d68` | `#4bb896` | Focus rings, verified email & delivery states |

## Typography

- **Display:** `Fraunces` (editorial serif, subtle optical weight) for page headings.
- **UI & body:** `Plus Jakarta Sans` (falling back to clean system sans).
- **Contracts & routes:** `IBM Plex Mono` (`tabular-nums`) for HTTP endpoints, IANA time zones, and state machines.

## Files

| File | Use |
|---|---|
| [mark.svg](mark.svg) | App icon and favicon |
| [banner.png](banner.png) | README header (`1280×360`) |
| [social-preview.png](social-preview.png) | GitHub social preview and Open Graph card (`1280×640`) |
