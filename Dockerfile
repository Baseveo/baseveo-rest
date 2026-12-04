FROM golang:1.26 AS build
WORKDIR /source
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/rest ./cmd/rest

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/rest /rest
EXPOSE 8002
ENTRYPOINT ["/rest"]
