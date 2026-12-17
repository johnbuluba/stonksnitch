# Brand

The canary sings what the brokers said: a snitch is a bird that sings, and its song
is a chart.

| Colour | Hex | Used for |
|---|---|---|
| Canary | `#FFD43B` | the bird, the main action, where you are |
| Canary deep | `#F2B705` | wing and tail, hover |
| Ink | `#17233B` | dark surfaces, text on light |
| Teal | `#2DD4B4` (on dark), `#0B7A6C` (on light) | the song, links, what is fine |
| Coral | `#F0624D` | beak and legs only |
| Slate | `#5B6B86` | the perch, muted text |

Type: Bricolage Grotesque for headings and the wordmark (narrow, heavy), Instrument
Sans for text, JetBrains Mono for code.

## Files

| File | What |
|---|---|
| `../public/favicon.svg` | the mark on its ink tile (favicon, chart icon) |
| `../src/assets/logo.svg` | the bird alone, for headers |
| `../src/assets/hero.svg` | the bird singing the slip |
| `../public/logo.png` | the mark, 512 px |
| `../public/og.png` | social card, 1200 × 630, from `og.html` |
| `../public/banner.png` | README banner, from `banner.html` |

The PNGs are rendered from the HTML files here with `task brand` (needs Chrome and
ImageMagick, and `npm ci` in `docs/` for the fonts).
