# Build context is the repository root (the Next app lives in ./web).
FROM node:22-slim AS build
WORKDIR /app
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund || npm install --no-audit --no-fund
COPY web/ .
# Browser-facing URLs are baked in at build time: where the visitor's browser reaches the API and log.
ARG NEXT_PUBLIC_API_URL=http://localhost:8080
ARG NEXT_PUBLIC_LOG_URL=http://localhost:8081
ARG NEXT_PUBLIC_ANCHOR_URL=http://localhost:8083
ENV NEXT_PUBLIC_API_URL=$NEXT_PUBLIC_API_URL NEXT_PUBLIC_LOG_URL=$NEXT_PUBLIC_LOG_URL NEXT_PUBLIC_ANCHOR_URL=$NEXT_PUBLIC_ANCHOR_URL NEXT_TELEMETRY_DISABLED=1
RUN npm run build

FROM node:22-slim
WORKDIR /app
ENV NODE_ENV=production PORT=3000 HOSTNAME=0.0.0.0 NEXT_TELEMETRY_DISABLED=1
COPY --from=build /app/.next/standalone ./
COPY --from=build /app/.next/static ./.next/static
COPY --from=build /app/public ./public
USER node
EXPOSE 3000
CMD ["node", "server.js"]
