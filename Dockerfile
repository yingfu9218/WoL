FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web ./web
ARG VERSION=0.2.0
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /wolweb .

FROM scratch
COPY --from=build /wolweb /wolweb
COPY --chown=65532:65532 deploy/data/ /data/
USER 65532:65532
ENV WOL_DB=/data/wolweb.db
EXPOSE 8080
ENTRYPOINT ["/wolweb"]
CMD ["-listen", "0.0.0.0:8080"]
