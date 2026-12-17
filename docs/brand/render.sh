#!/bin/sh
# Renders the PNGs in docs/public from the HTML and SVG sources. Run from docs/.
set -eu
chrome=${CHROME:-google-chrome}
shot() { # shot OUT WIDTH HEIGHT SCALE SOURCE
	"$chrome" --headless=new --no-sandbox --hide-scrollbars --allow-file-access-from-files \
		--default-background-color=00000000 --force-device-scale-factor="$4" \
		--window-size="$2,$3" --screenshot="$PWD/$1" "file://$PWD/$5" >/dev/null 2>&1
}
shot public/banner.png 1280 400 2 brand/banner.html
magick public/banner.png -resize 1920x public/banner.png
shot public/og.png 1200 630 1 brand/og.html
shot public/logo.png 512 512 1 public/favicon.svg
