FROM python:3.11-slim

# Runtime libs PaddlePaddle/OpenCV need on slim images.
RUN apt-get update \
    && apt-get install -y --no-install-recommends libgomp1 libglib2.0-0 libgl1 \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

# Bake the detection/recognition models into the image so container start
# needs no network and the healthcheck turns green fast. Keep this layer
# after pip install and before the code copy so app.py edits reuse it.
RUN python -c "from paddleocr import PaddleOCR; PaddleOCR(lang='latin', use_doc_orientation_classify=False, use_doc_unwarping=False, use_textline_orientation=False)"

COPY app.py .

EXPOSE 8000
CMD ["uvicorn", "app:app", "--host", "0.0.0.0", "--port", "8000"]
