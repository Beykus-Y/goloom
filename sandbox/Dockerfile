FROM python:3.12-slim
RUN apt-get update && apt-get install -y --no-install-recommends git bash coreutils findutils sed grep ripgrep && rm -rf /var/lib/apt/lists/* \
    && pip install --no-cache-dir python-docx pymupdf openpyxl pandas matplotlib requests
ENV PYTHONDONTWRITEBYTECODE=1 HOME=/tmp MPLCONFIGDIR=/tmp/matplotlib
WORKDIR /workspace
USER 10001:10001

COPY --chmod=0555 goloom-git-init /usr/local/bin/goloom-git-init
COPY goloom_worker.py /usr/local/lib/goloom_worker.py
