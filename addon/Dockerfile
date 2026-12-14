# This Dockerfile is used by the Home Assistant add-on build system.
ARG BUILD_FROM
FROM ${BUILD_FROM}

RUN apk add --no-cache ca-certificates tzdata

COPY rootfs /

RUN chmod a+x /run.sh && \
    if [ -f /usr/bin/renpho2mqtt ]; then chmod a+x /usr/bin/renpho2mqtt; fi

CMD [ "/run.sh" ]
