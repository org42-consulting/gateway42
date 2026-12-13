#!/bin/bash
# build-assets.sh — regenerate the self-hosted front-end assets.
#
# The dashboard must work on a customer network without internet, so nothing
# is loaded from a CDN at runtime. This script (run on a machine with internet,
# by a developer, never by install.sh) rebuilds:
#   static/tailwind.css   Tailwind preflight + the utilities the templates use
#
# Poppins (static/fonts, static/fonts.css) changes only when the font does;
# see the header of static/fonts.css.
set -euo pipefail
cd "$(dirname "$0")/.."

TAILWIND_VERSION=3.4.19
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

ROOT="$(pwd)"
printf '@tailwind base;\n@tailwind components;\n@tailwind utilities;\n' > "${WORK}/in.css"
cat > "${WORK}/tailwind.config.js" <<CFG
module.exports = { content: ["${ROOT}/templates/**/*.html", "${ROOT}/static/js/**/*.js", "${ROOT}/internal/web/**/*.go"] };
CFG

npx --yes "tailwindcss@${TAILWIND_VERSION}" -c "${WORK}/tailwind.config.js" \
    -i "${WORK}/in.css" -o "${WORK}/out.css" --minify

{
    printf '/* Tailwind CSS v%s (MIT License, https://tailwindcss.com): preflight plus the\n' "${TAILWIND_VERSION}"
    printf '   utilities the templates use, compiled ahead of time so the dashboard needs no\n'
    printf '   CDN and works on a network without internet. Loaded after gateway42.css, the\n'
    printf '   position the Play CDN stylesheet used to take. Regenerate with\n'
    printf '   scripts/build-assets.sh after adding a Tailwind class to a template. */\n'
    cat "${WORK}/out.css"
    echo
} > static/tailwind.css
echo "static/tailwind.css rebuilt"
