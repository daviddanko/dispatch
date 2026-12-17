FROM golang:1.26.12-alpine AS builder

WORKDIR /src
COPY go.mod .
COPY main.go .
COPY assets/ assets/

RUN CGO_ENABLED=0 go build -ldflags "-s -w" -o /dispatch .

FROM alpine:3.21
RUN apk add --no-cache openssh-client
COPY --from=builder /dispatch /dispatch

EXPOSE 5099
HEALTHCHECK --interval=60s --timeout=5s --start-period=5s --retries=3 CMD wget -qO- http://localhost:5099/health || exit 1
CMD ["/dispatch"]