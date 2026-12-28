---
version: alpha
name: Charter
description: The look of charterhq.io and docs.charterhq.io – a dark sea at night, agents as small cubes with faces, the boat that carries them.
colors:
  primary: "#f2f6fb"
  background: "#05070a"
  surface: "#0c1016"
  line: "#1c222b"
  muted: "#8b97a6"
  ink: "#0b0f14"
  sea:
    deep: "#2f5f8f"
    mid: "#5b9bd5"
    foam: "#c6dcf1"
    flag: "#cf6f6a"
    mast: "#8aa4bf"
    night: "#0b151f"
  cube:
    graphite: oklch(44% 0 0)
    teal: oklch(60% 0.1 182)
    sky: oklch(61% 0.1 240)
    violet: oklch(60% 0.13 290)
    orchid: oklch(62% 0.14 322)
    rose: oklch(62% 0.15 12)
    amber: oklch(70% 0.12 72)
    green: oklch(60% 0.11 162)
  light:
    background: "#ffffff"
    surface: "#f3f8fd"
    line: "#e2eaf2"
    primary: "#0f1d2b"
    muted: "#5b6b7c"
typography:
  display:
    fontFamily: IBM Plex Sans Variable
    fontSize: 72px
    fontWeight: 500
    lineHeight: 1
    letterSpacing: -0.035em
  h2:
    fontFamily: IBM Plex Sans Variable
    fontSize: 54px
    fontWeight: 500
    lineHeight: 1.05
    letterSpacing: -0.03em
  body:
    fontFamily: IBM Plex Sans Variable
    fontSize: 16px
    fontWeight: 400
    lineHeight: 1.55
  mono:
    fontFamily: IBM Plex Mono
    fontSize: 14px
    fontWeight: 400
    lineHeight: 1.6
rounded:
  sm: 4px
  md: 8px
  full: 999px
motion:
  rise:
    duration: 900ms
    timingFunction: cubic-bezier(0.2, 0.8, 0.2, 1)
  swap:
    duration: 600ms
    timingFunction: ease
  fan:
    duration: 900ms
    timingFunction: cubic-bezier(0.34, 1.56, 0.64, 1)
components:
  body:
    backgroundColor: "{colors.background}"
    textColor: "{colors.primary}"
  muted-text:
    backgroundColor: "{colors.background}"
    textColor: "{colors.muted}"
  card:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.primary}"
    rounded: "{rounded.md}"
  button-primary:
    backgroundColor: "{colors.primary}"
    textColor: "{colors.ink}"
    rounded: "{rounded.sm}"
  button-ghost:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.primary}"
    rounded: "{rounded.sm}"
  link:
    backgroundColor: "{colors.background}"
    textColor: "{colors.sea.mid}"
  light-body:
    backgroundColor: "{colors.light.background}"
    textColor: "{colors.light.primary}"
  light-muted:
    backgroundColor: "{colors.light.background}"
    textColor: "{colors.light.muted}"
  boat:
    backgroundColor: "{colors.sea.night}"
    textColor: "{colors.sea.foam}"
  warning:
    backgroundColor: "{colors.background}"
    textColor: "{colors.sea.flag}"
---

# Charter design

## Overview

Charter runs AI agents for real work, so the brand has to look calm and exact, not magic. The site is a dark sea at night: near-black background, sea blues as the only light, one coral accent taken from the flag of the boat. Agents are small cubes with two eyes, the same cubes as in the app. The product itself is the hero: real screens of Charter, not illustrations.

The site and the docs share these tokens. The site is dark only; the docs have a light and a dark theme.

## Colors

- **Background** (`#05070a`) and **surface** (`#0c1016`) carry everything. Lines are a step lighter (`#1c222b`), never a bright border.
- **Primary** text is a cool white; **muted** text is for leads and captions only.
- **Sea** is the brand: `deep` and `mid` for light, glows and links, `foam` for the sail and highlights, `flag` (coral) as the single warm accent – one beam, one warning, never a large area.
- **Cube** colours are the bodies of agent cubes and match the dark theme of the app. A cube's top is its body mixed 26% with white, its side 38% with black.
- **Light** is the light theme of the docs.

## Typography

IBM Plex Sans for everything, IBM Plex Mono for code and commands – the same pair as in the app. Headings are weight 500 with tight negative tracking; never bold 700. No full stop after a heading. Text over the light of the hero is white, never muted.

The name is not set in Plex: it is a drawing, see Logo.

## Logo

The boat and the name "Charter", files in `brand/logo/`: horizontal, stacked and the name alone, each for a light and a dark background. The name is Funnel Display 600 (SIL Open Font License) turned into outlines, with the pair "rt" opened by hand, so no page loads the font.

- Both stand on one grid: capitals are 7 pixels of the boat high, the gap is 2.6 pixels. Side by side, the middle of the capitals is the middle of the boat as it is drawn, with its water (the app, the files) or without it (the site), so the logo is in line with the text around it.
- Always with a capital C. In a running sentence the name is plain text in the font around it.
- Keep 2 pixels of the boat clear on every side. The logo is at least 20 px high; smaller than that, use the boat alone.
- Don't type the name in Funnel Display or another font in place of the drawing, and don't use Funnel Display for headings.

## Layout

Content sits in 1200 px with 24 px gutters. Sections are separated by dashed rails at the edges of the content and a hatched band with dots at the crossings. A product frame may span the full content width.

The site is drawn at 16 px to the rem and holds that up to a screen of 1728 px. Above it the root size grows evenly to 20 px at 2560 px and stops, so the content is 1500 px wide there. Sizes are in rem; px is for hairlines and radii only.

## Elevation & Depth

Depth comes from light, not shadows: a radial glow behind a frame, a still ray on the edge of the product window, a soft glow under a cube. Shadows are long, dark and low-contrast. Glass (backdrop blur) only on the floating header.

## Shapes

Radius 4 px for buttons, inputs and chips; 8 px for cards, frames, the header; full for pills. No radius above 14 px.

## Motion

- **Rise** (900 ms, `cubic-bezier(0.2, 0.8, 0.2, 1)`): the text of the first screen comes up 18–22 px. The headline only moves, it is never hidden, so it paints at once.
- **Swap** (600 ms ease): screens in the product frame cross-fade.
- **Fan** (900 ms, slight overshoot, 90 ms stagger): the letters of the footer wordmark lie flat and stand up one after another, hinged at their bottom edge, when the footer comes in; they fold back when it leaves.
- **Breath**: cubes drift a few degrees and blink, at 30 frames a second, only on screen.
- Scroll scenes are tied to scroll only where the range is long (the product frame straightening from a 26° tilt); short ranges play in time.
- Everything stops under `prefers-reduced-motion: reduce` and shows its final frame.

## Voice & Content

Short, concrete, about the work: what an agent does, who approves, what it costs. No "magic", no "revolutionary". Numbers with units. English on the site.

## Components

- **Buttons**: primary is a light gradient with dark ink; ghost is surface with a thin line. Height 36 or 42 px.
- **Shot**: a piece of the real UI in a frame, fading out to the right and down, with at most one small animation on top.
- **Cube**: the agent avatar, drawn by the same geometry as the app. On the landing page the cubes sit on the edge of the product window, look at the pointer and switch the screens; in the hero eight of them drift freely around the text, near and far, blink, and turn around with joy after a click, after a sign-up and now and then on their own, one at a time.
- **Boat**: the mascot on a 12×12 grid, six colours from the sea palette; as ASCII in the final section.

## Do's and Don'ts

- Do show real screens from the demo data; don't draw fake UI.
- Do keep one warm accent; don't add new hues outside the palette.
- Don't put a full-screen filter or blur on anything that moves.
- Don't hide the headline behind a script.

## Performance budget

On a phone (Lighthouse): performance ≥ 95, LCP ≤ 2.5 s, TBT ≤ 200 ms, CLS ≤ 0.05; the page ≤ 400 KB, scripts ≤ 100 KB gzip. The light of the sea is gradients that are only moved, never blurred live.
