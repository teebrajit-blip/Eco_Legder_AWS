# syntax=docker/dockerfile:1

# Build the React frontend. The empty VITE_API_URL makes API calls same-origin
# (served by the Go binary below) so session cookies work without CORS.
FROM node:22-alpine AS web
WORKDIR /web
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
ARG VITE_API_URL=""
ENV VITE_API_URL=${VITE_API_URL}
RUN npm run build

# Build the Go API binary.
FROM golang:1.25-alpine AS api
WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o /out/ecoledger-api ./cmd/api

# Single runtime image: Go API + static React bundle. Suitable for AWS App Runner.
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=api /out/ecoledger-api /usr/local/bin/ecoledger-api
COPY --from=web /web/dist /app/web
ENV WEB_DIST=/app/web \
    PORT=8080
EXPOSE 8080
CMD ["ecoledger-api"]
