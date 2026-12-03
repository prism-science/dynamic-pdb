import type { Metadata } from "next";
import { IBM_Plex_Mono, IBM_Plex_Sans } from "next/font/google";
import type { ReactNode } from "react";

import "./molstar-skin.scss";
// Precompiled from Tailwind inside the package; every utility is scoped under
// the .hetstar wrapper the viewer renders, and preflight is off.
import "@dynamic-pdb/hetstar/styles.css";
import "./globals.css";
import Analytics from "./components/Analytics";
import AppHeader from "./components/AppHeader";

// The site's two faces (globals.css): Plex Sans for names and prose, Plex Mono
// for labels and values.
const plexSans = IBM_Plex_Sans({
  subsets: ["latin"],
  weight: ["400", "500", "600", "700"],
  variable: "--font-ibm-plex-sans",
});
const plexMono = IBM_Plex_Mono({
  subsets: ["latin"],
  weight: ["400", "500", "600"],
  variable: "--font-ibm-plex-mono",
});

export const metadata: Metadata = {
  title: "dynamic-pdb",
  description: "Dynamic PDB workflows.",
  icons: {
    icon: [{ url: "/icon.png", type: "image/png", sizes: "512x512" }],
    apple: "/apple-touch-icon.png",
  },
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en" className={`${plexSans.variable} ${plexMono.variable}`}>
      <body>
        <AppHeader />
        <div className="appContent">{children}</div>
        <Analytics />
      </body>
    </html>
  );
}
