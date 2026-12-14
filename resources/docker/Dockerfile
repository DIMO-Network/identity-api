FROM golang:1.27 AS build

WORKDIR /build
COPY . ./

RUN make build

FROM gcr.io/distroless/static-debian13:nonroot AS final

LABEL maintainer="DIMO <hello@dimo.zone>"

USER nonroot:nonroot

COPY --from=build --chown=nonroot:nonroot /build/bin/identity-api /
COPY --from=build --chown=nonroot:nonroot /build/migrations /migrations

EXPOSE 8080
EXPOSE 8888

ENTRYPOINT ["/identity-api"]

