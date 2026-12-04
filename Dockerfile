FROM golang:1.26 AS build
WORKDIR /source
COPY . .
# Dependencies come from vendor/: the build needs no access to the private baseveo-go repo.
RUN CGO_ENABLED=0 go build -mod=vendor -trimpath -ldflags="-s -w" -o /out/rest ./cmd/rest

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/rest /rest
EXPOSE 8002
ENTRYPOINT ["/rest"]
