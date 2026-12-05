FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /reservations ./cmd/reservations

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /reservations /reservations
EXPOSE 8000
ENTRYPOINT ["/reservations"]
