/** @type {import('tailwindcss').Config} */
const path = require("path");
const plugin = require("tailwindcss/plugin");
const defaultTheme = require("tailwindcss/defaultTheme");
const daisyuiColorObj = require("daisyui/src/theming/index");

// Shape shared by both themes: tight radii and quick, flat buttons.
const shape = {
  "--rounded-box": "0.625rem",
  "--rounded-btn": "0.375rem",
  "--rounded-badge": "0.25rem",
  "--animation-btn": "0.15s",
  "--animation-input": "0.15s",
  "--btn-focus-scale": "1",
  "--tab-radius": "0.375rem",
};

module.exports = {
  daisyui: {
    // Palette shared with Silicon Exchange: near-black surfaces, one cyan
    // accent, a violet secondary, hairline borders.
    themes: [
      {
        light: {
          ...shape,
          primary: "#0072a3",
          "primary-content": "#ffffff",
          secondary: "#6d4aff",
          "secondary-content": "#ffffff",
          accent: "#6d4aff",
          "accent-content": "#ffffff",
          neutral: "#6b6b6b",
          "neutral-content": "#e3e3e3",
          "base-100": "#f4f4f4",
          "base-200": "#ffffff",
          "base-300": "#ebebeb",
          "base-content": "#1f1f1f",
          info: "#0072a3",
          success: "#15803d",
          warning: "#a16207",
          error: "#b91c1c",
        },
      },
      {
        dark: {
          ...shape,
          primary: "#3ee6ff",
          "primary-content": "#00161b",
          secondary: "#7c5cff",
          "secondary-content": "#ffffff",
          accent: "#7c5cff",
          "accent-content": "#ffffff",
          neutral: "#8b94a3",
          "neutral-content": "#2a3039",
          "base-100": "#07080a",
          "base-200": "#0c0e11",
          "base-300": "#171b22",
          "base-content": "#e7eaef",
          info: "#38bdf8",
          success: "#4ade80",
          warning: "#fbbf24",
          error: "#f87171",
        },
      },
    ],
  },
  darkMode: ["class", '[data-theme="dark"]'],
  content: [
    path.join(__dirname, "index.html"),
    path.join(__dirname, "src/**/*.{js,ts,jsx,tsx}"),
  ],
  plugins: [
    require("daisyui"),
    plugin(({ addVariant }) => {
      addVariant("dark", '&[data-theme="dark"]');
    }),
    require("tailwindcss-animate"),
  ],
  theme: {
    extend: {
      fontFamily: {
        // Inter for reading, Space Grotesk for page titles only.
        sans: ['"Inter Variable"', ...defaultTheme.fontFamily.sans],
        display: ['"Space Grotesk Variable"', ...defaultTheme.fontFamily.sans],
        mono: ['"JetBrains Mono Variable"', ...defaultTheme.fontFamily.mono],
      },
      colors: {
        border: daisyuiColorObj["neutral-content"],
        input: daisyuiColorObj["base-content"],
        ring: daisyuiColorObj["base-content"],
        background: daisyuiColorObj["base-100"],
        foreground: daisyuiColorObj["base-content"],
        primary: {
          DEFAULT: daisyuiColorObj["primary"],
          foreground: daisyuiColorObj["primary-content"],
        },
        secondary: {
          DEFAULT: daisyuiColorObj["secondary"],
          foreground: daisyuiColorObj["secondary-content"],
        },
        destructive: {
          DEFAULT: daisyuiColorObj["error"],
          foreground: daisyuiColorObj["error-content"],
        },
        muted: {
          DEFAULT: daisyuiColorObj["base-300"],
          foreground: daisyuiColorObj["base-content"],
        },
        accent: {
          DEFAULT: daisyuiColorObj["accent"],
          foreground: daisyuiColorObj["accent-content"],
        },
        popover: {
          DEFAULT: daisyuiColorObj["base-200"],
          foreground: daisyuiColorObj["base-content"],
        },
        card: {
          DEFAULT: daisyuiColorObj["base-100"],
          foreground: daisyuiColorObj["base-content"],
        },
      },
      borderRadius: {
        lg: "var(--rounded-btn)",
        md: "calc(var(--rounded-btn) - 2px)",
        sm: "calc(var(--rounded-btn) - 4px)",
      },
      keyframes: {
        "accordion-down": {
          from: { height: "0" },
          to: { height: "var(--radix-accordion-content-height)" },
        },
        "accordion-up": {
          from: { height: "var(--radix-accordion-content-height)" },
          to: { height: "0" },
        },
        "caret-blink": {
          "0%, 70%, 100%": { opacity: "1" },
          "20%, 50%": { opacity: "0" },
        },
      },
      animation: {
        "accordion-down": "accordion-down 0.2s ease-out",
        "accordion-up": "accordion-up 0.2s ease-out",
        "caret-blink": "caret-blink 1.25s ease-out infinite",
      },
    },
  },
};
