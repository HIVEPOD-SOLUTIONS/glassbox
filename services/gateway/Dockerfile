# Build context is the repository root (services share ./lib).
FROM golang:1.23 AS build
WORKDIR /src
COPY lib ./lib
COPY services/gateway ./services/gateway
RUN cd services/gateway && CGO_ENABLED=0 GOWORK=off go build -o /out/app .

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/app /app
COPY services/gateway/tools /tools
ENV TOOLS_DIR=/tools
ENTRYPOINT ["/app"]
