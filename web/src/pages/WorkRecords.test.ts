import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { queryClient } from "../lib/query";
import { t } from "../lib/i18n.svelte";
import { cleanWorkCondition, localDayRangeISO, type WorkHeatmap, type WorkQuery } from "../lib/workRecords";
import { workHeatmapTranslations, workTranslations } from "../locales/work";
import ConsolePageTestHost from "../test/ConsolePageTestHost.svelte";
import WorkRecords from "./WorkRecords.svelte";

const record = { id:"op_one",kind:"operation",action:"agent.create",actor_type:"user",actor_id:"user",object_type:"agent",object_id:"agt_one",object_version:1,title:"分析 Agent",project_id:"",run_id:"",parent_id:"",request_id:"req_one",client_id:"client_one",page_id:"page_one",entry_type:"browser",sequence:0,outcome:"succeeded",occurred_at:"2026-09-16T00:00:00Z",received_at:"2026-09-16T00:00:00Z",finished_at:"2026-09-16T00:00:01Z",refs:{agent_id:"agt_one"},before:{},after:{name:"分析 Agent"},error_code:"" };
function mock() {
  const queries: WorkQuery[] = [];const cleared:unknown[]=[];
  vi.stubGlobal("fetch",vi.fn(async (input:string|URL|Request,init?:RequestInit)=>{
    const path=String(input);let data:unknown={items:[]};
    if(path.endsWith("/work-records/query")){queries.push(JSON.parse(String(init?.body)));data={items:[record],total:1};}
    else if(path.endsWith("/work-records/op_one"))data={record,children:[],links:[{kind:"agent",id:"agt_one",title:"分析 Agent",url:"/agents?agent=agt_one",deleted:false}]};
    else if(path.endsWith("/work-records/clear")){cleared.push(JSON.parse(String(init?.body)));data={deleted:1};}
    return new Response(JSON.stringify({data}),{headers:{"content-type":"application/json"}});
  }));return {queries,cleared};
}
afterEach(()=>{cleanup();queryClient.clear();vi.unstubAllGlobals();});
describe("work history",()=>{
  it("queries globally, applies and resets advanced filters, and expands inline details without assistant or saved-filter UI",async()=>{
    const calls=mock();render(ConsolePageTestHost,{page:WorkRecords});
    expect(await screen.findByText("分析 Agent")).toBeInTheDocument();
    expect(screen.queryByRole("button",{name:t("work.assistant")})).not.toBeInTheDocument();
    expect(screen.queryByText(t("work.selectAll"))).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    expect(calls.queries[0].filter).toEqual({
      join: "and",
      conditions: [{ field: "kind", operator: "eq", value: "operation" }]
    });
    await fireEvent.input(screen.getByPlaceholderText(t("work.search")),{target:{value:"agt_one"}});
    await fireEvent.click(screen.getByRole("button",{name:t("work.apply")}));
    await waitFor(()=>expect(calls.queries.at(-1)?.search).toBe("agt_one"));
    const advancedBtn = screen.getByRole("button",{name:t("work.advanced")});
    expect(advancedBtn.querySelector(".rounded-full")).toBeNull();
    await fireEvent.click(advancedBtn);
    expect(screen.queryByPlaceholderText(t("work.filterName"))).not.toBeInTheDocument();
    expect(screen.queryByRole("combobox",{name:t("work.saved")})).not.toBeInTheDocument();
    await fireEvent.click(screen.getByLabelText(t("work.changes")));
    expect(advancedBtn.querySelector(".rounded-full")).not.toBeNull();
    await fireEvent.click(screen.getByRole("button",{name:t("work.apply")}));
    await waitFor(()=>expect(calls.queries.at(-1)?.include_changes).toBe(true));
    await fireEvent.click(screen.getByRole("button",{name:t("work.reset")}));
    await waitFor(()=>expect(calls.queries.at(-1)?.include_changes).toBe(false));
    expect(advancedBtn.querySelector(".rounded-full")).toBeNull();
    await fireEvent.click(await screen.findByRole("button",{name:`${t("work.detail")} op_one`}));
    expect(await screen.findByText(t("work.related"))).toBeInTheDocument();
    expect(screen.getByText(t("work.before"))).toBeInTheDocument();
  });
  it("requires confirmation before clearing and supplies a cutoff",async()=>{
    const calls=mock();render(ConsolePageTestHost,{page:WorkRecords});await screen.findByText("分析 Agent");
    await fireEvent.click(screen.getByRole("button",{name:t("work.clear")}));
    expect(calls.cleared).toEqual([]);expect(screen.getByText(t("work.clearHint"))).toBeInTheDocument();
    const buttons=screen.getAllByRole("button",{name:t("work.clear")});await fireEvent.click(buttons.at(-1)!);
    await waitFor(()=>expect(calls.cleared).toEqual([{confirm:true,query:expect.objectContaining({until:expect.any(String)})}]));
  });
  it("normalizes nested groups and supplies all nine complete dictionaries",()=>{
    expect(cleanWorkCondition({join:"and",conditions:[{join:"or",conditions:[{field:"action",operator:"contains",value:"fork"},{field:"title",operator:"eq",value:""}]}]})).toEqual({join:"and",conditions:[{join:"or",conditions:[{field:"action",operator:"contains",value:"fork"}]}]});
    for (const bundle of [workTranslations, workHeatmapTranslations]) {
      expect(Object.keys(bundle)).toHaveLength(9);
      for(const dict of Object.values(bundle)){expect(Object.keys(dict)).toEqual(Object.keys(bundle["en-US"]));expect(Object.values(dict).every(v=>typeof v==="string"&&v.length>0)).toBe(true);}
    }
  });
  it("localizes git/resource/checkpoint action labels, guards invalid timestamps, and filters by project",async()=>{
    const extraRecords = [
      { ...record, id: "op_commit", action: "project.commit", object_type: "project", title: "Repo commit", occurred_at: "not-a-valid-date" },
      { ...record, id: "op_merge", action: "project.merge-worktree", object_type: "project", title: "Worktree merge" },
      { ...record, id: "op_pr", action: "project.create-pr", object_type: "project", title: "PR creation" },
      { ...record, id: "op_val", action: "resource.validate", object_type: "resource", title: "Resource check" }
    ];
    const queries: WorkQuery[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
      const path = String(input);
      let data: unknown = { items: [] };
      if (path.endsWith("/work-records/query")) {
        queries.push(JSON.parse(String(init?.body)));
        data = { items: extraRecords, total: extraRecords.length };
      }
      return new Response(JSON.stringify({ data }), { headers: { "content-type": "application/json" } });
    }));

    render(ConsolePageTestHost, { page: WorkRecords });
    expect(await screen.findByText("Repo commit")).toBeInTheDocument();
    expect(screen.queryByText("project.commit")).not.toBeInTheDocument();
    expect(screen.queryByText("project.merge-worktree")).not.toBeInTheDocument();
    expect(screen.queryByText("project.create-pr")).not.toBeInTheDocument();
    expect(screen.queryByText("resource.validate")).not.toBeInTheDocument();

    const projectSelect = screen.getByRole("combobox", { name: t("work.project") }) as HTMLSelectElement;
    await fireEvent.change(projectSelect, { target: { value: "project-test" } });
    await fireEvent.click(screen.getByRole("button", { name: t("work.apply") }));
    await waitFor(() => {
      const last = queries.at(-1);
      const conds = (last?.filter && "conditions" in last.filter ? last.filter.conditions : undefined) ?? [];
      const projectConds = conds.filter((c) => "field" in c && c.field === "project_id");
      expect(projectConds).toEqual([{ field: "project_id", operator: "eq", value: "project-test" }]);
    });

    await fireEvent.change(projectSelect, { target: { value: "" } });
    await fireEvent.click(screen.getByRole("button", { name: t("work.apply") }));
    await waitFor(() => {
      const last = queries.at(-1);
      const conds = (last?.filter && "conditions" in last.filter ? last.filter.conditions : undefined) ?? [];
      const projectConds = conds.filter((c) => "field" in c && c.field === "project_id");
      expect(projectConds).toEqual([]);
    });
  });

  it("renders contribution heatmap, filters by clicked day cell, toggles off, and hides raw IDs in main cards", async () => {
    const heatmapData: WorkHeatmap = {
      days: [
        { date: "2026-09-15", count: 1 },
        { date: "2026-09-16", count: 6 }
      ],
      total: 7,
      active_days: 2,
      current_streak: 2,
      start_date: "2025-09-17",
      end_date: "2026-09-16"
    };
    const queries: WorkQuery[] = [];
    const heatmapUrls: string[] = [];
    const detailedRecord = {
      ...record,
      id: "op_readable",
      action: "issue.create",
      object_type: "issue",
      object_id: "iss_01a2b3c4d5e6",
      title: "Fix login redirect",
      client_id: "deadbeef1234",
      page_id: "cafebabe5678"
    };

    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
      const path = String(input);
      let data: unknown = { items: [] };
      if (path.includes("/work-records/heatmap")) {
        heatmapUrls.push(path);
        data = heatmapData;
      } else if (path.endsWith("/work-records/query")) {
        queries.push(JSON.parse(String(init?.body)));
        data = { items: [detailedRecord], total: 1 };
      }
      return new Response(JSON.stringify({ data }), { headers: { "content-type": "application/json" } });
    }));

    const { container } = render(ConsolePageTestHost, { page: WorkRecords });
    expect(await screen.findByText("Fix login redirect")).toBeInTheDocument();

    // Main activity card should stay human-readable and avoid dumping raw UUIDs/hashes.
    expect(screen.queryByText("iss_01a2b3c4d5e6")).not.toBeInTheDocument();
    expect(screen.queryByText(/deadbeef/)).not.toBeInTheDocument();
    expect(screen.queryByText(/cafebabe/)).not.toBeInTheDocument();

    await waitFor(() => {
      expect(heatmapUrls.length).toBeGreaterThan(0);
      expect(screen.getByText(t("work.heatmap.totalYear", { count: 7 }))).toBeInTheDocument();
      expect(screen.getByText(t("work.heatmap.activeDays", { count: 2 }))).toBeInTheDocument();
      expect(screen.getByText(t("work.heatmap.streak", { count: 2 }))).toBeInTheDocument();
    });

    const activeCell = container.querySelector<HTMLButtonElement>('[data-heatmap-date="2026-09-16"]');
    expect(activeCell).not.toBeNull();
    expect(activeCell?.getAttribute("data-heatmap-level")).toBe("4");
    expect(activeCell?.getAttribute("title")).toBe(
      t("work.heatmap.dayCount", { date: "2026-09-16", count: 6 })
    );

    const expectedRange = localDayRangeISO("2026-09-16")!;
    await fireEvent.click(activeCell!);
    await waitFor(() => {
      expect(queries.at(-1)?.from).toBe(expectedRange.from);
      expect(queries.at(-1)?.until).toBe(expectedRange.until);
    });
    expect(activeCell?.getAttribute("aria-pressed")).toBe("true");
    // Heatmap date selection must not light up the advanced filter dot.
    expect(screen.getByRole("button", { name: t("work.advanced") }).querySelector(".rounded-full")).toBeNull();
    expect(
      await screen.findByText(t("work.heatmap.selectedDay", { date: "2026-09-16", count: 1 }))
    ).toBeInTheDocument();

    // Clicking the clear-date button resets the day filter.
    await fireEvent.click(screen.getByRole("button", { name: t("work.heatmap.clearDate") }));
    await waitFor(() => {
      expect(queries.at(-1)?.from).toBeUndefined();
      expect(queries.at(-1)?.until).toBeUndefined();
    });
    expect(activeCell?.getAttribute("aria-pressed")).toBe("false");

    // Clicking the same day cell twice toggles selection on and then back off.
    await fireEvent.click(activeCell!);
    await waitFor(() => expect(activeCell?.getAttribute("aria-pressed")).toBe("true"));
    await fireEvent.click(activeCell!);
    await waitFor(() => {
      expect(activeCell?.getAttribute("aria-pressed")).toBe("false");
      expect(queries.at(-1)?.from).toBeUndefined();
      expect(queries.at(-1)?.until).toBeUndefined();
    });
  });
});
