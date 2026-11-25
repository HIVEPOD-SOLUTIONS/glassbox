import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  // The verifier is compiled to WASM (`make wasm`) and loaded in the browser.
  webpack: (config) => {
    config.experiments = { ...config.experiments, asyncWebAssembly: true };
    return config;
  },
};

export default nextConfig;
