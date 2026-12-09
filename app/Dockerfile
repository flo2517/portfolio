# Image finale : binaire Go statique sur distroless, non-root, ~10 Mo.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY web ./web
ARG GIT_SHA=dev
ARG BUILD_TIME=
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /portfolio .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /portfolio /portfolio
ARG GIT_SHA=dev
ARG BUILD_TIME=
ENV GIT_SHA=$GIT_SHA BUILD_TIME=$BUILD_TIME
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/portfolio"]
