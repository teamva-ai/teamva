<script lang="ts">
  import { localeInfo, t } from "../lib/i18n.svelte";
  import { defaultScheduleConfig, fromZonedLocal, toZonedLocal, validTimezone, type ScheduleConfig } from "../lib/scheduleConfig";
  import Input from "./Input.svelte";
  import ModelPicker from "./ModelPicker.svelte";
  import Select from "./Select.svelte";
  import DatePicker from "./DatePicker.svelte";
  import Button from "./Button.svelte";
  import Checkbox from "./Checkbox.svelte";
  import Field from "./Field.svelte";

  let { value = $bindable<ScheduleConfig>(defaultScheduleConfig()), disabled = false }: { value?: ScheduleConfig; disabled?: boolean } = $props();
  const id = $props.id();
  let expressions = $state<Partial<Record<ScheduleConfig["kind"], string>>>({});
  let zoneDraft = $state(value.timezone);
  let invalidWall = $state("");
  let onceTouched = $state(false);
  $effect(() => { zoneDraft = value.timezone; });
  const weekdays = [1, 2, 3, 4, 5, 6, 0];
  const supportedZones = (() => {
    try { return Intl.supportedValuesOf?.("timeZone") ?? []; } catch { return []; }
  })();
  const zones = $derived([
    ...new Set(["UTC", ...supportedZones, ...(validTimezone(value.timezone) ? [value.timezone] : [])])
  ]);
  const presets = $derived([
    { expr: "0 * * * *", label: t("schedules.presetHourly") },
    { expr: "0 9 * * *", label: t("schedules.presetDaily") },
    { expr: "0 9 * * 1-5", label: t("schedules.presetWeekdays") },
    { expr: "0 9 1 * *", label: t("schedules.presetMonthly") }
  ]);
  const showOnceError = $derived(value.kind === "once" && !value.expression && (onceTouched || Boolean(invalidWall)));
  const dayLabel = (day: number) => new Intl.DateTimeFormat(localeInfo.value, { weekday: "short", timeZone: "UTC" }).format(new Date(Date.UTC(2024, 0, 7 + day)));

  function nextUnusedTime(times: string[]): string {
    const existing = new Set(times);
    const last = times[times.length - 1] ?? "08:00";
    const match = /^(\d{2}):(\d{2})$/.exec(last);
    const baseHour = match ? Number(match[1]) : 9;
    const baseMin = match ? match[2] : "00";
    for (let offset = 1; offset <= 24; offset++) {
      const candidate = `${String((baseHour + offset) % 24).padStart(2, "0")}:${baseMin}`;
      if (!existing.has(candidate)) return candidate;
    }
    return "09:00";
  }

  function applyOnceOffsetHours(hours: number) {
    const target = new Date(Date.now() + hours * 3_600_000);
    target.setSeconds(0, 0);
    invalidWall = "";
    onceTouched = true;
    value = { ...value, expression: target.toISOString() };
  }

  function applyOnceTomorrowMorning() {
    const tomorrow = new Date(Date.now() + 86_400_000);
    const zonedDate = toZonedLocal(tomorrow.toISOString(), value.timezone).slice(0, 10);
    if (!zonedDate) return;
    setWall(`${zonedDate}T09:00`);
  }

  function setKind(kind: ScheduleConfig["kind"]) {
    expressions[value.kind] = value.expression;
    value = { ...value, kind, expression: expressions[kind] ?? "" };
    invalidWall = "";
    onceTouched = false;
  }
  function setTime(index: number, time: string) {
    value = { ...value, times: value.times.map((item, i) => i === index ? time : item) };
  }
  function setDay(day: number, checked: boolean) {
    value = { ...value, weekdays: checked ? [...new Set([...value.weekdays, day])] : value.weekdays.filter((item) => item !== day) };
  }
  function setWall(wall: string) {
    onceTouched = true;
    const expression = fromZonedLocal(wall, value.timezone);
    invalidWall = expression ? "" : wall;
    value = { ...value, expression };
  }
  function setZone() {
    const timezone = zoneDraft.trim();
    if (timezone === value.timezone) return;
    const wall = invalidWall || toZonedLocal(value.expression, value.timezone);
    value = { ...value, timezone, expression: value.kind === "once" && wall && validTimezone(timezone) ? fromZonedLocal(wall, timezone) : value.expression };
    invalidWall = value.kind === "once" && wall && (!value.expression || !validTimezone(timezone)) ? wall : "";
  }
</script>

<fieldset {disabled} class="grid min-w-0 gap-4">
  <Field label={t("schedules.scheduleKind")}>
    <Select value={value.kind} onchange={(event) => setKind(event.currentTarget.value as ScheduleConfig["kind"])}>
      <option value="daily">{t("scheduleEditor.daily")}</option>
      <option value="weekly">{t("scheduleEditor.weekly")}</option>
      <option value="once">{t("schedules.once")}</option>
      <option value="cron">{t("schedules.cron")}</option>
    </Select>
  </Field>

  {#if value.kind === "daily" || value.kind === "weekly"}
    <fieldset class="grid min-w-0 gap-2">
      <legend class="mb-2 text-xs font-medium text-secondary">{t("scheduleEditor.times")}</legend>
      <div class="flex flex-wrap gap-3">
      {#each value.times as time, index}
        <div class="flex min-w-0 items-end gap-2">
          <div class="w-40 min-w-0">
            <Field label={t("scheduleEditor.time", { index: index + 1 })}>
              <DatePicker type="time" step="60" required bind:value={() => value.times[index], (next) => setTime(index, next)} />
            </Field>
          </div>
          <Button disabled={value.times.length <= 1} aria-label={t("scheduleEditor.removeTime", { index: index + 1 })} onclick={() => { value = { ...value, times: value.times.filter((_, i) => i !== index) }; }}>−</Button>
        </div>
      {/each}
      </div>
      <div><Button disabled={value.times.length >= 64} onclick={() => { value = { ...value, times: [...value.times, nextUnusedTime(value.times)] }; }}>{t("scheduleEditor.addTime")}</Button></div>
    </fieldset>
  {/if}

  {#if value.kind === "weekly"}
    <fieldset class="grid min-w-0 gap-2" aria-describedby={value.weekdays.length ? undefined : `${id}-weekday-error`}>
      <legend class="mb-2 text-xs font-medium text-secondary">{t("scheduleEditor.weekdays")}</legend>
      <div class="flex flex-wrap gap-x-4 gap-y-2">
        {#each weekdays as day}
          <label class="flex items-center gap-2 text-sm"><Checkbox inheritField={false} bind:checked={() => value.weekdays.includes(day), (checked) => setDay(day, checked)} />{dayLabel(day)}</label>
        {/each}
      </div>
      {#if !value.weekdays.length}<small id={`${id}-weekday-error`} class="text-xs text-danger">{t("scheduleEditor.chooseWeekday")}</small>{/if}
    </fieldset>
  {:else if value.kind === "once"}
    <Field label={t("scheduleEditor.dateTime")}>
      <DatePicker
        type="datetime-local"
        step="any"
        required
        aria-invalid={showOnceError || undefined}
        aria-describedby={showOnceError ? `${id}-date-error` : undefined}
        onblur={() => { onceTouched = true; }}
        bind:value={() => invalidWall || toZonedLocal(value.expression, value.timezone), setWall}
      />
      <div class="flex flex-wrap gap-2">
        <Button controlSize="sm" type="button" onclick={() => applyOnceOffsetHours(1)}>+1h</Button>
        <Button controlSize="sm" type="button" onclick={applyOnceTomorrowMorning}>Tomorrow 09:00</Button>
      </div>
      {#if showOnceError}<small id={`${id}-date-error`} class="text-xs text-danger">{t("scheduleEditor.invalidDate")}</small>{/if}
    </Field>
  {:else if value.kind === "cron"}
    <Field label={t("schedules.cronExpression")}>
      <Input bind:value={value.expression} required spellcheck="false" placeholder="0 9 * * *" />
      <div class="flex flex-wrap gap-2" role="group" aria-label={t("scheduleEditor.cronPreset")}>
        {#each presets as preset (preset.expr)}
          <Button controlSize="sm" type="button" title={preset.expr} onclick={() => { value = { ...value, expression: preset.expr }; }}>{preset.label}</Button>
        {/each}
      </div>
    </Field>
  {/if}

  <Field label={t("schedules.timezone")} hint={t("scheduleEditor.timezoneHint", { timezone: value.timezone })}>
    <ModelPicker
      models={zones}
      label={t("schedules.timezone")}
      bind:value={zoneDraft}
      {disabled}
      required
      ariaInvalid={!validTimezone(zoneDraft)}
      oninput={(next) => { zoneDraft = next; setZone(); }}
      oncommit={(next) => { zoneDraft = next; setZone(); }}
    />
  </Field>
  {#if value.kind === "daily"}
    <p class="text-xs text-muted">{t("scheduleEditor.summaryDaily", { times: value.times.join(", "), timezone: value.timezone })}</p>
  {:else if value.kind === "weekly"}
    <p class="text-xs text-muted">{t("scheduleEditor.summaryWeekly", { weekdays: weekdays.filter((day) => value.weekdays.includes(day)).map(dayLabel).join(", "), times: value.times.join(", "), timezone: value.timezone })}</p>
  {/if}
</fieldset>
