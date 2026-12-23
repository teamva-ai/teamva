<script lang="ts">
  import { CalendarDays, Flame } from "lucide-svelte";
  import { localeInfo, t } from "../lib/i18n.svelte";
  import {
    formatLocalDateKey,
    heatmapLevel,
    parseLocalDateKey,
    type WorkHeatmap
  } from "../lib/workRecords";

  interface HeatmapCell {
    date: string;
    count: number;
    level: 0 | 1 | 2 | 3 | 4;
    month: number;
    dayOfMonth: number;
    dateObj: Date;
  }

  let {
    data,
    selectedDate = "",
    loading = false,
    onSelectDate
  }: {
    data?: WorkHeatmap;
    selectedDate?: string;
    loading?: boolean;
    onSelectDate: (date: string) => void;
  } = $props();

  const anchorEnd = $derived.by(() => {
    const parsed = data?.end_date ? parseLocalDateKey(data.end_date) : null;
    if (parsed) return parsed;
    const now = new Date();
    return new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0);
  });

  const countByDate = $derived.by(() => {
    const map = new Map<string, number>();
    for (const day of data?.days ?? []) {
      if (day && typeof day.date === "string" && typeof day.count === "number") {
        map.set(day.date, day.count);
      }
    }
    return map;
  });

  const maxCount = $derived.by(() => {
    let max = 0;
    for (const count of countByDate.values()) {
      if (count > max) max = count;
    }
    return max;
  });

  const weeks = $derived.by(() => {
    const end = anchorEnd;
    const start = new Date(end.getFullYear(), end.getMonth(), end.getDate() - 364, 0, 0, 0, 0);
    // Align the first column to Sunday so every column runs Sun..Sat.
    start.setDate(start.getDate() - start.getDay());

    const lastDay = new Date(
      end.getFullYear(),
      end.getMonth(),
      end.getDate() + (6 - end.getDay()),
      0,
      0,
      0,
      0
    );

    const cols: Array<Array<HeatmapCell | null>> = [];
    const cursor = new Date(start.getTime());
    const endTime = end.getTime();

    while (cursor.getTime() <= lastDay.getTime()) {
      const col: Array<HeatmapCell | null> = [];
      for (let row = 0; row < 7; row++) {
        if (cursor.getTime() > endTime) {
          col.push(null);
        } else {
          const dateObj = new Date(cursor.getTime());
          const dateKey = formatLocalDateKey(dateObj);
          const count = countByDate.get(dateKey) ?? 0;
          col.push({
            date: dateKey,
            count,
            level: heatmapLevel(count, maxCount),
            month: dateObj.getMonth(),
            dayOfMonth: dateObj.getDate(),
            dateObj
          });
        }
        cursor.setDate(cursor.getDate() + 1);
      }
      cols.push(col);
    }
    return cols;
  });

  const monthLabels = $derived.by(() => {
    const formatter = new Intl.DateTimeFormat(localeInfo.value, { month: "short" });
    const labels: Array<{ colIndex: number; label: string }> = [];
    const earlyMonthStart = weeks
      .slice(1, 3)
      .some((col) => col.some((cell) => cell !== null && cell.dayOfMonth === 1));

    weeks.forEach((col, colIndex) => {
      if (colIndex === 0) {
        if (!earlyMonthStart) {
          const first = col.find((cell) => cell !== null);
          if (first) labels.push({ colIndex, label: formatter.format(first.dateObj) });
        }
        return;
      }
      const firstOfMonth = col.find((cell) => cell !== null && cell.dayOfMonth === 1);
      if (firstOfMonth) {
        labels.push({ colIndex, label: formatter.format(firstOfMonth.dateObj) });
      }
    });
    return labels;
  });

  const weekdayLabels = $derived.by(() => {
    const formatter = new Intl.DateTimeFormat(localeInfo.value, { weekday: "short" });
    // Fixed reference dates in January 2026: Mon=5, Wed=7, Fri=9.
    return {
      1: formatter.format(new Date(2026, 0, 5)),
      3: formatter.format(new Date(2026, 0, 7)),
      5: formatter.format(new Date(2026, 0, 9))
    } as Record<number, string>;
  });

  function cellTooltip(cell: HeatmapCell): string {
    return cell.count > 0
      ? t("work.heatmap.dayCount", { date: cell.date, count: cell.count })
      : t("work.heatmap.dayEmpty", { date: cell.date });
  }

  function handleCellClick(date: string) {
    onSelectDate(selectedDate === date ? "" : date);
  }

  const totalCount = $derived(data?.total ?? 0);
  const activeDays = $derived(data?.active_days ?? 0);
  const currentStreak = $derived(data?.current_streak ?? 0);
</script>

<section
  class="border-b border-border bg-surface px-5 py-4"
  aria-label={t("work.heatmap.title")}
  data-work-heatmap
>
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2 text-xs">
    <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
      <span class="font-semibold text-text">
        {t("work.heatmap.totalYear", { count: totalCount })}
      </span>
      <span class="inline-flex items-center gap-1 text-muted">
        <CalendarDays size={13} aria-hidden="true" />
        {t("work.heatmap.activeDays", { count: activeDays })}
      </span>
      <span class="inline-flex items-center gap-1 text-muted">
        <Flame size={13} aria-hidden="true" />
        {t("work.heatmap.streak", { count: currentStreak })}
      </span>
    </div>
    {#if loading && !data}
      <span class="text-2xs text-muted">{t("common.loading")}</span>
    {/if}
  </div>

  <div class="overflow-x-auto pb-1">
    <div class="heatmap-frame inline-grid min-w-max gap-y-1.5">
      <div class="heatmap-months" style:--heatmap-cols={weeks.length}>
        <div class="heatmap-weekday-spacer" aria-hidden="true"></div>
        <div class="heatmap-month-track">
          {#each monthLabels as item (`${item.colIndex}-${item.label}`)}
            <span
              class="heatmap-month-label"
              style:grid-column={item.colIndex + 1}
            >
              {item.label}
            </span>
          {/each}
        </div>
      </div>

      <div class="heatmap-body">
        <div class="heatmap-weekdays" aria-hidden="true">
          {#each [0, 1, 2, 3, 4, 5, 6] as row}
            <span class="heatmap-weekday-label">{weekdayLabels[row] ?? ""}</span>
          {/each}
        </div>

        <div
          class="heatmap-grid"
          style:--heatmap-cols={weeks.length}
          role="group"
          aria-label={t("work.heatmap.title")}
        >
          {#each weeks as col, colIndex (colIndex)}
            <div class="heatmap-col">
              {#each col as cell, rowIndex (rowIndex)}
                {#if cell}
                  {@const isSelected = selectedDate === cell.date}
                  {@const label = cellTooltip(cell)}
                  <button
                    type="button"
                    class="heatmap-cell"
                    class:is-selected={isSelected}
                    data-heatmap-date={cell.date}
                    data-heatmap-level={cell.level}
                    title={label}
                    aria-label={label}
                    aria-pressed={isSelected}
                    onclick={() => handleCellClick(cell.date)}
                  ></button>
                {:else}
                  <span class="heatmap-spacer" aria-hidden="true"></span>
                {/if}
              {/each}
            </div>
          {/each}
        </div>
      </div>
    </div>
  </div>

  <div class="mt-2.5 flex flex-wrap items-center justify-between gap-2 text-2xs text-muted">
    <span>{t("work.heatmap.clickHint")}</span>
    <div class="flex items-center gap-1.5" aria-hidden="true">
      <span>{t("work.heatmap.less")}</span>
      {#each [0, 1, 2, 3, 4] as level}
        <span class="heatmap-legend-swatch" data-heatmap-level={level}></span>
      {/each}
      <span>{t("work.heatmap.more")}</span>
    </div>
  </div>
</section>

<style>
  [data-work-heatmap] {
    --cell-size: 11px;
    --cell-gap: 3px;
    --weekday-width: 30px;
  }

  .heatmap-months {
    display: flex;
    align-items: flex-end;
    gap: 6px;
  }

  .heatmap-weekday-spacer {
    width: var(--weekday-width);
    flex-shrink: 0;
  }

  .heatmap-month-track {
    display: grid;
    grid-template-columns: repeat(var(--heatmap-cols, 53), var(--cell-size));
    column-gap: var(--cell-gap);
    height: 15px;
    align-items: end;
  }

  .heatmap-month-label {
    font-size: 11px;
    line-height: 1;
    color: var(--color-text-muted);
    white-space: nowrap;
    overflow: visible;
  }

  .heatmap-body {
    display: flex;
    align-items: flex-start;
    gap: 6px;
  }

  .heatmap-weekdays {
    width: var(--weekday-width);
    flex-shrink: 0;
    display: grid;
    grid-template-rows: repeat(7, var(--cell-size));
    row-gap: var(--cell-gap);
  }

  .heatmap-weekday-label {
    font-size: 10px;
    line-height: var(--cell-size);
    color: var(--color-text-muted);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .heatmap-grid {
    display: grid;
    grid-auto-flow: column;
    grid-template-columns: repeat(var(--heatmap-cols, 53), var(--cell-size));
    column-gap: var(--cell-gap);
  }

  .heatmap-col {
    display: grid;
    grid-template-rows: repeat(7, var(--cell-size));
    row-gap: var(--cell-gap);
  }

  .heatmap-cell,
  .heatmap-legend-swatch {
    width: var(--cell-size, 11px);
    height: var(--cell-size, 11px);
    display: inline-block;
    flex-shrink: 0;
    border-radius: 2px;
    padding: 0;
    border: 1px solid rgb(27 31 35 / 6%);
    background: #ebedf0;
  }

  .heatmap-cell {
    display: block;
    cursor: pointer;
    position: relative;
    transition: transform 100ms ease, border-color 100ms ease;
  }

  .heatmap-cell:hover {
    transform: scale(1.18);
    border-color: rgb(27 31 35 / 32%);
    z-index: 1;
  }

  .heatmap-cell.is-selected {
    outline: 2px solid var(--color-ink);
    outline-offset: 1px;
    z-index: 2;
  }

  .heatmap-spacer {
    width: var(--cell-size);
    height: var(--cell-size);
    display: block;
  }

  [data-heatmap-level="0"] {
    background: #ebedf0;
  }
  [data-heatmap-level="1"] {
    background: #9be9a8;
  }
  [data-heatmap-level="2"] {
    background: #40c463;
  }
  [data-heatmap-level="3"] {
    background: #30a14e;
  }
  [data-heatmap-level="4"] {
    background: #216e39;
  }

  :global(:root[data-theme="dark"]) .heatmap-cell,
  :global(:root[data-theme="dark"]) .heatmap-legend-swatch {
    border-color: rgb(255 255 255 / 6%);
  }

  :global(:root[data-theme="dark"]) .heatmap-cell:hover {
    border-color: rgb(255 255 255 / 38%);
  }

  :global(:root[data-theme="dark"]) [data-heatmap-level="0"] {
    background: #21262d;
  }
  :global(:root[data-theme="dark"]) [data-heatmap-level="1"] {
    background: #0e4429;
  }
  :global(:root[data-theme="dark"]) [data-heatmap-level="2"] {
    background: #006d32;
  }
  :global(:root[data-theme="dark"]) [data-heatmap-level="3"] {
    background: #26a641;
  }
  :global(:root[data-theme="dark"]) [data-heatmap-level="4"] {
    background: #39d353;
  }
</style>
