---
name: working-with-shadow-dom
description: Works with open and closed shadow DOM and iframes using cdp MCP tools, JavaScript, and viewport coordinate input. Use when an element is visible but selectors, accessibility refs, or page snapshots do not expose the actual control.
---

# Working With Shadow DOM and Iframes

Use this skill when page state or interaction depends on a web component,
shadow root, or iframe.

## Quick start

- Use screenshots first to confirm the target is visible.
- For open shadow roots, use `evaluate` to inspect through `element.shadowRoot`.
- For closed shadow roots, use `click coord:x,y` or other viewport-coordinate
  input; JavaScript selectors cannot traverse the closed root.
- For iframes, use `list_frames` and `switch_frame` (works best on out-of-process
  iframes; verify same-origin switches with `get_page_content`/`page_snapshot`,
  or fall back to `click coord:x,y`).
- After coordinate input, verify with another screenshot or visible page state.

## Use this skill for

- visible controls hidden behind web components or iframes
- custom elements whose inner DOM is not in `page_snapshot`
- deciding between JavaScript inspection, frame switching, and compositor-level coordinate input

## Read next

- Tool details, iframe caveats, and limits: [references/shadow-dom.md](references/shadow-dom.md)
- General live loop: [../operating-cdp-cli/SKILL.md](../operating-cdp-cli/SKILL.md)
