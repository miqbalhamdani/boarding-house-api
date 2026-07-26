# ocr-service

Stateless OCR sidecar for payment-proof scanning. Image bytes in, recognized
text lines out. It has no MinIO credentials and no receipt knowledge — the Go
API fetches the proof image, posts it here, and parses the returned lines in
`internal/proofscan`.

## Contract

### `POST /ocr`

- Body: raw image bytes (`application/octet-stream`), JPG/PNG/WEBP, ≤ 5 MB.
- `200`:

  ```json
  {
    "lines": [
      {"text": "Rp 2.000.000", "confidence": 0.987, "box": [[x1,y1],[x2,y2],[x3,y3],[x4,y4]]}
    ]
  }
  ```

  Lines are sorted top-to-bottom, then left-to-right.
- `400` body is empty or not a decodable image; `413` body over 5 MB;
  `500` inference error.

### `GET /healthz`

Returns `200 {"status":"ok"}`. The model loads during startup, so the server
does not answer at all until it is ready — a passing healthcheck means OCR is
actually usable.

## Run locally

```bash
docker build -t bh-ocr ocr-service
docker run --rm -p 8000:8000 bh-ocr

curl -s http://localhost:8000/healthz
curl -s --data-binary @receipt.jpg -H 'Content-Type: application/octet-stream' \
  http://localhost:8000/ocr | python3 -m json.tool
```

Or via compose (service name `ocr`, reachable from the API as `http://ocr:8000`):

```bash
docker compose up --build ocr
```

## End-to-end smoke test

1. `docker compose up --build` — wait for `ocr` to report healthy (first build
   is slow: the image bakes the Paddle models).
2. Sanity-check OCR directly with the curl above using a real transfer
   screenshot.
3. In Bruno (`bruno/`): log in on the Tenant Portal → `Presign Tenant Upload`
   (category `payment-proof`) → POST the file to the presigned URL →
   `Submit Payment Proof`.
4. `docker compose logs -f api` — the proof-scan worker (scanner `paddle`)
   picks the proof up within ~30s and records the outcome.
5. `Get Payment Detail` in Bruno: `proof.extracted_amount`,
   `extracted_transfer_date`, `ai_recommendation`, and `ai_notes` should be
   populated; the frontend review panel renders them as-is.
