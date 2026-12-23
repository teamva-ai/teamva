# First-Run Onboarding, Navigation & Action-First Workbench

## Overview

When Teamva starts in an empty state (no user-created agents and built-in agent Lumi has no configured revision), the onboarding wizard opens automatically as a full-screen translucent backdrop with a centered dialog over `/workbench`:

- Opening the default entry (`/` or `/workbench`) opens the onboarding dialog automatically.
- Direct links or bookmarks to subpages (e.g. `/settings`) are not interrupted; a non-blocking setup banner appears at the top so the user can launch the wizard on demand.
- `/onboarding` normalizes to `/workbench` and opens the wizard.
- "Settings → Programming CLI → Re-run setup guide" reopens the wizard at any time without mutating server dismissal state.
- Clicking the backdrop does not close the wizard; users either complete it or go through the explicit skip confirmation.

## 3-Step Onboarding Flow

1. **Step 1 — Welcome (`stepWelcome`)**
   - Presents Teamva's 3-step workflow in scannable cards: connect a local folder, assign tasks to an AI team, and review work safely with isolated branches & approvals.
   - Single clear primary CTA ("Get Started") instead of an upfront CLI diagnostics table.

2. **Step 2 — Configure Lumi's Model (`stepModel`)**
   - Automatically detects ready, authenticated local coding CLIs (Codex, OpenCode, Claude Code, Pi, etc.) and displays them as selectable cards with a `<ModelPicker>` for Lumi.
   - Users without a logged-in CLI can click **"Configure API Key"** to open `<ModelAPISetup>` in a nested modal (keys stay in the local 0600 `teamva-model-providers.json` file; never stored in `app.db`, logs, or diagnostics).
   - Full CLI diagnostics (`<ProgrammingToolsPanel>`) are tucked inside a collapsible disclosure ("Having trouble? View CLI diagnostics & install guide").
   - **"Save & Continue"** commits Lumi's `agent_service_id` and `model` via `PATCH /v1/agents/{lumi.id}` and advances to Step 3. The button remains disabled until a ready engine and model are selected (or Lumi is already configured).
   - **Explicit Skip Confirmation**: Skipping model setup is never a one-click default. Clicking **"Skip for now, browse only"** opens an inline warning alert explaining that AI tasks and chats cannot run without a model, requiring a second explicit click (**"Yes, skip for now"**) to proceed without configuring a model.

3. **Step 3 — Connect First Folder (`stepWorkspace`)**
   - Optional 1-click local folder connection using `<DirectoryPicker>` (`POST /computers/:id/resource-register` → `POST /projects/:id/resources` → `POST /projects/:id/resources/:rid/validate`).
   - Completing or skipping Step 3 persists `PUT /v1/system/onboarding { dismissed: true }` and lands directly on `/workbench`.
   - The secondary Feature Tour modal does not auto-pop after onboarding (`autoOpen={false}` in `ConsoleShell`); users can still open it manually from the `?` help button in the top bar.

## 3-Tier Sidebar Navigation

To reduce visual clutter while preserving all routes and deep links:

- **Core Workspace** (always expanded): Home (`/workbench`), Tasks (`/issues`), Branch Chat (`/conversations`), Changes (`/changes`).
- **Project Setup** (collapsible secondary group, collapsed by default unless the active route is inside it): Resources (`/resources`), Memories (`/memories`), Schedules (`/schedules`).
- **AI Team**: Agents (`/agents`, showing an amber attention dot when no agent is configured), Skills & MCP (`/skills`).
- **Compact Bottom Utility Strip** (3-column footer): Inspirations (`/inspirations`), Work Records (`/work-records`), Settings (`/settings`).

## Action-First Workbench Launchpad (`/workbench`)

- **Top Context Strip**: Project title (with default-project rename protection), inline note editing, connected folder count or quick **"Add folder"** modal trigger, and active agent / **"Set up model"** pill.
- **Centered Hero Composer**: Prompt input with `Task` vs `Branch Chat` mode toggle, agent selector (when >1 configured agent exists), Enter-to-send submission, and 3 quick-start template chips.
- **Progressive Activity Section**: Empty projects show no `0 / 0 / 0 / 0` stat cards. Once a project has tasks, schedules, resources, or memories, a compact summary strip and activity cards render below the hero composer.

## Detection & Persistence

- `needed` is derived server-side (not stored): `true` when there are no non-deleted user agents (`system_role <> 'general'`) and Lumi has no `current_revision_id`.
- `dismissed` is stored in `app_metadata` under key `onboarding:<userID>` (boolean). No SQLite schema changes are required.
- API: `GET /v1/system/onboarding` → `{ dismissed, needed }`, `PUT /v1/system/onboarding` `{ dismissed }`.
