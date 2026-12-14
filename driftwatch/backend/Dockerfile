# DriftWatch backend — static Go binary in a distroless image.
#   docker build -t driftwatch-backend .
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY . .
# Commit go.sum (run `go mod tidy` once) for reproducible builds; tidy keeps this
# working even if it is missing.
RUN go mod tidy
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/server /server
ENV PORT=8080
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/server"]
