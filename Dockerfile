# diskcat in a small image, for the NAS case: mount the drives read-only,
# keep the catalog on a volume, and serve the UI.
FROM golang:1.22-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/diskcat .

FROM alpine:3.20

RUN adduser -D -u 10001 diskcat
COPY --from=build /out/diskcat /usr/local/bin/diskcat

USER diskcat
ENV DISKCAT_DB=/data/catalog.db
VOLUME ["/data"]
EXPOSE 8080

ENTRYPOINT ["diskcat"]
CMD ["serve", "--addr", "0.0.0.0:8080"]
