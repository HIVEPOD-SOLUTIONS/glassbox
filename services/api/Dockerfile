# Build context is the repository root (services share ./lib).
FROM golang:1.23 AS build
WORKDIR /src
COPY lib ./lib
COPY services/api ./services/api
RUN cd services/api && CGO_ENABLED=0 GOWORK=off go build -o /out/app .

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/app /app
COPY specs /specs
ENV SPECS_DIR=/specs
ENTRYPOINT ["/app"]
