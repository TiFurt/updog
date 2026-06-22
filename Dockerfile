# syntax=docker/dockerfile:1

# ---- build stage ----
FROM golang:1.23-alpine AS build
WORKDIR /src

# Cache module downloads. (UpDog has no third-party deps, but this keeps the
# layer order correct if any are added later.)
COPY go.mod ./
RUN go mod download

COPY . .

# Static, stripped binary. CGO off => no libc dependency and Go's pure-Go DNS
# resolver, both of which we want inside a minimal container.
ENV CGO_ENABLED=0 GOOS=linux
RUN go build -trimpath -ldflags="-s -w" -o /out/updog .

# ---- run stage ----
# distroless/static (not scratch) ships CA certificates — required so HTTPS
# checks don't fail with x509 errors — and a non-root user, with a near-zero
# footprint and no shell/package manager to attack.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/updog /updog

EXPOSE 8080
USER nonroot:nonroot

# The binary binds :$PORT at runtime (Render injects PORT); EXPOSE is docs only.
ENTRYPOINT ["/updog"]
