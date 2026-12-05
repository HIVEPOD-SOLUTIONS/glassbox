import type { ReactNode } from "react";
import type { Metadata, Viewport } from "next";
import "./fonts.css";
import "./globals.css";
import { Shell } from "@/components/shell";
import { Footer } from "@/components/footer";

export const metadata: Metadata = {
  title: "Glassbox",
  description: "Aid you can check. Every rule, decision, agent action and payout has a signed receipt.",
};

export const viewport: Viewport = {
  themeColor: "#0F100D",
  colorScheme: "dark",
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en">
      <head>
        {["dm-sans-latin", "space-mono-400-latin", "space-mono-700-latin"].map((f) => (
          <link key={f} rel="preload" as="font" type="font/woff2" href={`/fonts/${f}.woff2`} crossOrigin="anonymous" />
        ))}
      </head>
      <body>
        <Shell>
          {children}
          <Footer />
        </Shell>
      </body>
    </html>
  );
}
