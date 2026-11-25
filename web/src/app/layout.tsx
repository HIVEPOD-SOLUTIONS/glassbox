import type { ReactNode } from "react";

export const metadata = {
  title: "Glassbox",
  description: "Aid you can check. Every step has a signed receipt.",
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en">
      <body>{children}</body>
    </html>
  );
}
