#!/bin/bash
set -eu

model=/models/ggml-small.bin
if [ ! -s "$model" ]; then
  curl --fail --location --retry 3 \
    https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small.bin \
    --output "$model.download"
  mv "$model.download" "$model"
fi

exec whisper-server \
  --model "$model" \
  --language "${WHISPERCPP_LANGUAGE:-ru}" \
  --host 0.0.0.0 \
  --port 8080 \
  --public /srv/whispercpp/public \
  --no-gpu \
  --threads "${WHISPERCPP_THREADS:-4}"
