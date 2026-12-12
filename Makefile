BINARY := diskcat

.PHONY: build test vet fmt check run clean

build:
	go build -trimpath -o $(BINARY) .

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -l -w .

check: fmt vet test

run: build
	./$(BINARY) disks

clean:
	rm -f $(BINARY)
