FROM python:3.13-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends osmium-tool ca-certificates tini \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /app
COPY pyproject.toml ./
COPY punviewer ./punviewer
RUN pip install --no-cache-dir .

RUN useradd --system --uid 10001 --home /data pun && mkdir -p /data && chown pun /data
USER pun
ENV DATA_DIR=/data PYTHONUNBUFFERED=1
VOLUME ["/data"]
EXPOSE 8000

ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["uvicorn", "punviewer.api:app", "--host", "0.0.0.0", "--port", "8000", "--proxy-headers", "--forwarded-allow-ips", "*"]
