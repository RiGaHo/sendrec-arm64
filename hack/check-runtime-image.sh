#!/usr/bin/env bash
set -euo pipefail

docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges   --entrypoint /bin/sh "$1" -ec '
    test "$(id -u):$(id -g)" = 10001:10001
    ffmpeg -version
    ffprobe -version
    whisper-cli --help >/dev/null 2>&1
    test -s /app/models/std.rnnn
    test -x /app/sendrec
  '
