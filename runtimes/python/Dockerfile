# Python function runtime. Build from this directory:
#   docker build -t ontology-runtime-python runtimes/python
# The image serves example_functions.py. For your own functions, build FROM this image, COPY your
# module next to ontology_runtime.py and override CMD, e.g.:
#   FROM ontology-runtime-python
#   COPY my_functions.py /app/
#   CMD ["python3", "/app/my_functions.py"]
FROM python:3.12-slim
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PORT=9100
WORKDIR /app
COPY ontology_runtime.py example_functions.py /app/
RUN useradd --uid 10001 --no-create-home --shell /usr/sbin/nologin runtime
USER 10001
EXPOSE 9100
HEALTHCHECK --interval=30s --timeout=3s CMD ["python3", "-c", "import os,urllib.request; urllib.request.urlopen('http://127.0.0.1:%s/healthz' % os.environ.get('PORT', '9100'), timeout=2)"]
CMD ["python3", "/app/example_functions.py"]
