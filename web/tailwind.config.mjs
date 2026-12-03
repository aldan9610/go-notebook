// Tailwind configuration of go-notebook. DaisyUI supplies the component
// classes (buttons, inputs, modals…); the notebook-specific styles live in
// src/app.css and the class names are scanned from the templates and app.js.
import daisyui from 'daisyui';
import { fileURLToPath } from 'node:url';

// absolute paths: Tailwind resolves content globs against the working
// directory, not against this file
const templates = fileURLToPath(new URL('../internal/web/templates/', import.meta.url));
const scripts = fileURLToPath(new URL('../internal/web/static/js/', import.meta.url));

export default {
  content: [templates + '**/*.html', scripts + '**/*.js'],
  theme: {
    extend: {
      fontFamily: {
        sans: ['Inter', 'Segoe UI', 'system-ui', 'Noto Sans', 'Ubuntu', 'sans-serif'],
        mono: ['JetBrains Mono', 'Fira Code', 'SFMono-Regular', 'Menlo', 'Consolas', 'DejaVu Sans Mono', 'monospace'],
      },
      boxShadow: {
        cell: '0 1px 2px rgba(0, 0, 0, 0.06), 0 1px 6px rgba(0, 0, 0, 0.04)',
        cellActive: '0 0 0 2px var(--fallback-p, #4f46e5)40, 0 2px 8px rgba(0, 0, 0, 0.08)',
      },
    },
  },
  plugins: [daisyui],
  daisyui: {
    themes: ['light', 'dark'],
    logs: false,
  },
};
