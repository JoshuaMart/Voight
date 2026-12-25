# Modified from the original: apt-archive.sh, so that apt still finds its packages.
FROM haproxy:2.0.5
COPY apt-archive.sh /tmp/apt-archive.sh
RUN sh /tmp/apt-archive.sh

RUN apt-get update && apt-get install -y curl 

COPY haproxy.cfg /usr/local/etc/haproxy/haproxy.cfg
