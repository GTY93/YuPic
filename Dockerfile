FROM node:24-bookworm-slim AS web
WORKDIR /app
COPY package*.json ./
RUN npm ci
COPY . .
RUN npx vite build
FROM golang:1.25-bookworm AS build
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.* ./
RUN go mod download
COPY *.go ./
COPY --from=web /app/dist ./dist
RUN CGO_ENABLED=1 go build -buildvcs=false -o /yp .
FROM debian:bookworm-slim
WORKDIR /app
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates libvips-tools webp libjpeg-turbo-progs \
 && cwebp -version && command -v jpegtran && rm -rf /var/lib/apt/lists/*
COPY --from=build /yp /app/yupic
RUN mkdir data && chown 1000:1000 data
USER 1000:1000
ENV YP_ADDR=0.0.0.0:8097
EXPOSE 8097
ENTRYPOINT ["/app/yupic"]
