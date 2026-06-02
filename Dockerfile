# Derleme (Build) Aşaması
FROM golang:1.25-alpine AS builder

# Gerekli sistem paketlerini yükle
RUN apk update && apk add --no-cache git ca-certificates

WORKDIR /app

# Bağımlılıkları kopyala ve indir
COPY go.mod go.sum ./
RUN go mod download

# Kaynak kodları kopyala
COPY . .

# Uygulamayı statik olarak derle (CGO kapalı)
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o main ./cmd/api

# Çalıştırma (Run) Aşaması
FROM alpine:latest

RUN apk --no-cache add ca-certificates tzdata

WORKDIR /app

# Sadece derlenmiş binary'yi kopyala
COPY --from=builder /app/main .

# Uygulama portunu belirt
EXPOSE 8080

# API'yi çalıştır
CMD ["./main"]
