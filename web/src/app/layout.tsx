import type { ReactNode } from "react";
import type { Metadata, Viewport } from "next";
import { DM_Sans, Space_Mono } from "next/font/google";
import "./globals.css";
import { Shell } from "@/components/shell";
import { Footer } from "@/components/footer";

const sans = DM_Sans({ subsets: ["latin"], weight: ["400", "500", "600", "700"], variable: "--font-dm-sans", display: "swap" });
const mono = Space_Mono({ subsets: ["latin"], weight: ["400", "700"], variable: "--font-space-mono", display: "swap" });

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
    <html lang="en" className={`${sans.variable} ${mono.variable}`}>
      <body>
        <Shell>
          {children}
          <Footer />
        </Shell>
      </body>
    </html>
  );
}
