FROM scratch
COPY pagehost /pagehost
COPY workers/ /workers/
USER 65532:65532
ENTRYPOINT ["/pagehost", "-listen=:8080", "-pages=p.webapps.sh", "-gateway=c.indre.io", "-archive=/workers"]
