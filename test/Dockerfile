FROM debian:12

RUN groupadd -g 1001 container \
    && useradd -u 1001 -g container -d /home/container -s /bin/bash container \
    && mkdir -p /home/container \
    && chown container:container /home/container \
    && chmod 700 /home/container

WORKDIR /home/container
VOLUME ["/home/container"]
