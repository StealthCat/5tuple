# Stand-in for harness self-tests only.
FROM python:3.13-alpine
COPY collector.py /collector.py
USER 65534:65534
ENTRYPOINT ["python3", "-u", "/collector.py"]
