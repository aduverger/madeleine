import { defineConfig } from "vitepress";

export default defineConfig({
  title: "Madeleine",
  description:
    "Historical context for coding agents, attached to the files they explore.",
  base: "/madeleine/",
  cleanUrls: true,
  lastUpdated: true,

  head: [
    ["link", { rel: "icon", type: "image/png", href: "/madeleine/madeleine-icon.png" }],
  ],

  themeConfig: {
    logo: "/madeleine-icon.png",
    siteTitle: "Madeleine",

    nav: [
      { text: "Docs", link: "/docs/getting-started", activeMatch: "/docs/" },
      { text: "Blog", link: "/blog/", activeMatch: "/blog/" },
      { text: "Releases", link: "https://github.com/aduverger/madeleine/releases" },
    ],

    sidebar: {
      "/docs/": [
        {
          text: "Documentation",
          items: [
            { text: "Getting Started", link: "/docs/getting-started" },
            { text: "How It Works", link: "/docs/how-it-works" },
            { text: "CLI & Tools", link: "/docs/cli-and-tools" },
            { text: "Architecture & Security", link: "/docs/architecture" },
          ],
        },
      ],
      "/blog/": [
        {
          text: "Blog",
          items: [
            { text: "All Articles", link: "/blog/" },
            {
              text: "The Codebase Is the Memory Index",
              link: "/blog/the-codebase-is-the-memory-index",
            },
          ],
        },
      ],
    },

    socialLinks: [
      { icon: "github", link: "https://github.com/aduverger/madeleine" },
    ],

    search: {
      provider: "local",
    },

    footer: {
      message: "Released under the Apache-2.0 License.",
      copyright: "Madeleine — Local-first memory for coding agents.",
    },
  },
});
