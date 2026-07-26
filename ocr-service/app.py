"""OCR sidecar for payment-proof scanning.

A deliberately dumb, stateless box: image bytes in, recognized text lines out.
It knows nothing about receipts, bills, or the object store — all receipt
parsing and judgement live in the Go API (internal/proofscan). Keeping this
service generic means swapping the OCR engine later changes nothing upstream.
"""

import asyncio
import io
import threading
from contextlib import asynccontextmanager

import numpy as np
from fastapi import FastAPI, Request, Response
from fastapi.responses import JSONResponse
from PIL import Image, UnidentifiedImageError

# Mirrors storage.MaxProofFileSize in the Go API (5 MB presign policy cap).
MAX_BODY_BYTES = 5 * 1024 * 1024

ocr = None
# PaddleOCR pipelines are not thread-safe; serialize inference. Throughput
# need is tiny (worker scans at most 5 proofs per 30s poll).
infer_lock = threading.Lock()


@asynccontextmanager
async def lifespan(app: FastAPI):
    global ocr
    from paddleocr import PaddleOCR

    # Load at startup, not lazily: the compose healthcheck then gates the API
    # on real readiness, and the first scan doesn't eat a model load inside
    # the worker's 60s budget. Screenshots are upright, so the orientation
    # and unwarping stages are disabled. Indonesian is plain-ASCII Latin, so
    # the English PP-OCRv5 recognition model covers it (there is no 'latin'
    # model in the default v5 pipeline).
    ocr = PaddleOCR(
        lang="en",
        use_doc_orientation_classify=False,
        use_doc_unwarping=False,
        use_textline_orientation=False,
    )
    yield


app = FastAPI(lifespan=lifespan)


@app.get("/healthz")
def healthz():
    return {"status": "ok"}


def _decode(body: bytes) -> np.ndarray:
    # PIL handles JPG/PNG/WEBP (cv2's WEBP support is spotty across builds).
    img = Image.open(io.BytesIO(body))
    img = img.convert("RGB")
    # PaddleOCR expects a BGR ndarray when given raw pixels.
    return np.ascontiguousarray(np.array(img)[:, :, ::-1])


def _infer(img: np.ndarray) -> list[dict]:
    with infer_lock:
        results = ocr.predict(img)

    lines = []
    for res in results:
        texts = res.get("rec_texts") or []
        scores = res.get("rec_scores") or []
        polys = res.get("rec_polys")
        for i, text in enumerate(texts):
            poly = polys[i] if polys is not None and i < len(polys) else None
            box = np.asarray(poly).tolist() if poly is not None else None
            lines.append(
                {
                    "text": text,
                    "confidence": float(scores[i]) if i < len(scores) else 0.0,
                    "box": box,
                }
            )

    # Reading order: top-to-bottom, then left-to-right, so the client never
    # has to re-derive layout from boxes.
    def key(line):
        if not line["box"]:
            return (0.0, 0.0)
        ys = [p[1] for p in line["box"]]
        xs = [p[0] for p in line["box"]]
        return (min(ys), min(xs))

    lines.sort(key=key)
    return lines


@app.post("/ocr")
async def run_ocr(request: Request) -> Response:
    body = await request.body()
    if len(body) > MAX_BODY_BYTES:
        return JSONResponse(status_code=413, content={"error": "image exceeds 5 MB"})
    if not body:
        return JSONResponse(status_code=400, content={"error": "empty body"})

    try:
        img = _decode(body)
    except (UnidentifiedImageError, OSError, ValueError):
        return JSONResponse(status_code=400, content={"error": "body is not a decodable image"})

    try:
        lines = await asyncio.to_thread(_infer, img)
    except Exception:  # inference blew up; the caller fails closed
        return JSONResponse(status_code=500, content={"error": "ocr inference failed"})

    return JSONResponse(content={"lines": lines})
