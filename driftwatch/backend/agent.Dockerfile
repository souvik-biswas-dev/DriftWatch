# DriftWatch agent — runs next to Docker and pushes container state to the backend.
#   docker build -f agent.Dockerfile -t driftwatch-agent .
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY . .
RUN go mod tidy
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/agent ./cmd/agent

# Root is required to read /var/run/docker.sock (owned by root:docker). The
# agent only performs read-only GET calls (list + inspect).
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/agent /agent
# The agent never reports itself as an "extra container".
LABEL driftwatch.ignore="true"
ENTRYPOINT ["/agent"]
