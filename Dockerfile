FROM node:24-bookworm-slim AS web
WORKDIR /app
COPY package*.json ./
RUN npm ci
COPY . .
RUN npx vite build
FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.* ./
RUN go mod download
COPY main.go .
COPY --from=web /app/dist ./dist
RUN CGO_ENABLED=1 go build -buildvcs=false -o /yp .
FROM debian:bookworm-slim
WORKDIR /app
COPY --from=build /yp /app/yupic
RUN mkdir data && chown 1000:1000 data
USER 1000:1000
ENV YP_ADDR=:8097
EXPOSE 8097
ENTRYPOINT ["/app/yupic"]
