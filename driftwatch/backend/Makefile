.PHONY: run agent test vet build clean tidy
tidy:   ; go mod tidy
run:    ; go run ./cmd/server
agent:  ; go run ./cmd/agent
test:   ; go test -race -count=1 ./...
vet:    ; go vet ./...
build:  ; mkdir -p bin && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/ ./cmd/server ./cmd/agent
clean:  ; rm -rf bin
