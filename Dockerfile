FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -o /out/igrec ./cmd/igrec

FROM debian:bookworm-slim
# ca-certificates: outgoing HTTPS. openssl: signs Apple Wallet passes.
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates openssl && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=build /out/igrec /usr/local/bin/igrec
ENV ADDR=:8080
ENV DATABASE_URL=sqlite://data/igrec.db
RUN mkdir -p /app/data
EXPOSE 8080
CMD ["igrec"]
