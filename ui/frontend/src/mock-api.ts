// SOFCAT_VITE_MOCK_ONLY — this module exists so `npm run dev` and the public
// demo build can render the UI in a plain browser. vite.config.ts resolves it
// only in development and demo modes, and the production-bundle gate greps for
// this marker.
import type { AcceptedOperation, SofCatApi, OperationStatus } from "./api.ts";
import {
  type MockItem,
  STORES,
  UNBRANDED,
  brandingOverride,
  dialogView,
  icons,
  offline,
  categoryFilter,
  navPlacement,
  progress,
  scrollbar,
  serial,
  slowList,
  storeName,
  unbranded,
} from "./mock-stores.ts";
import { isTerminalState } from "./state.ts";

const MOCK_MARKER = "SOFCAT_VITE_MOCK_ONLY";
const MOCK_USER = "ACME\\demo";

const store = STORES[storeName()];
const items: MockItem[] = store.items;

const handlers: ((status: OperationStatus) => void)[] = [];
let operationCounter = 0;

function accept(): AcceptedOperation {
  operationCounter += 1;
  return {
    operationId: `${MOCK_MARKER}-op-${operationCounter}`,
    accepted: true,
    queuedAtUtc: new Date().toISOString(),
    requestedBy: MOCK_USER,
  };
}

type MockEvent = [delayMs: number, status: Partial<OperationStatus>];

// The apps closeBlockingApps has closed this session.
const closedApps = new Set<string>();

function sequence(item: MockItem, removing: boolean): MockEvent[] {
  const phase = removing ? "Removing" : "Installing";
  const queued: MockEvent = [0, { state: "Queued", message: "Waiting for the service." }];
  const { outcome, reason = "", apps = [], dependency } = item.mock ?? {};

  if (outcome === "fail") {
    return [
      queued,
      [400, { state: "Downloading", progressPercent: 40 }],
      [900, { state: "ItemFailed", message: reason }],
      [
        1200,
        {
          state: "Failed",
          message: "run reported a failure",
          errorCode: "install_failed",
          errorMessage: reason,
        },
      ],
    ];
  }

  if (outcome === "missing") {
    return [
      queued,
      [900, { state: "Deferred", message: reason, errorCode: "missing_software", errorMessage: reason }],
    ];
  }

  // Once closeBlockingApps has closed its apps, a blocked item goes through.
  if (outcome === "blocked" && !apps.every((app) => closedApps.has(app))) {
    return [
      queued,
      [400, { state: "Downloading", progressPercent: 60 }],
      [
        900,
        {
          state: "Deferred",
          message: reason,
          errorCode: "blocked_by_running_app",
          errorMessage: reason,
          blockingApps: apps,
        },
      ],
    ];
  }

  // No terminal record: the watch call rejects, exercising the stream_ended UI.
  if (outcome === "no-terminal") {
    return [queued, [400, { state: "Downloading", progressPercent: 30 }]];
  }

  // The download is slow enough to Cancel, which the service allows until
  // the installer starts.
  const events: MockEvent[] = [
    queued,
    [300, { state: "Downloading", progressPercent: 20 }],
    [700, { state: "Downloading", progressPercent: 55 }],
    [1100, { state: "Downloading", progressPercent: 90 }],
  ];
  let at = 1100;
  // A dependency item carries its own identity and resets the percentage.
  if (dependency && !removing) {
    events.push(
      [(at += 400), { state: "Downloading", progressPercent: 10, ...dependency }],
      [(at += 400), { state: "ItemCompleted", progressPercent: 100, ...dependency }],
    );
  }
  // The service measures only downloads; an install or removal has no percent.
  events.push(
    [(at += 400), { state: phase }],
    [(at += 600), { state: "ItemCompleted", progressPercent: 100 }],
    [(at += 400), { state: "Succeeded", message: "run completed" }],
  );
  return events;
}

type MockRequest = { item: MockItem; removing: boolean; placement: string };
const acceptedOperations = new Map<string, MockRequest>();

function mutate(itemName: string, removing: boolean, placement = ""): Promise<AcceptedOperation> {
  const item = items.find((candidate) => candidate.itemName === itemName);
  if (!item) {
    return Promise.reject(new Error(`unknown item ${itemName}`));
  }
  if (placement && !item.placements?.some((candidate) => candidate.name === placement)) {
    return Promise.reject(new Error(`invalid_params: unknown placement ${placement} for ${itemName}`));
  }
  const accepted = accept();
  acceptedOperations.set(accepted.operationId ?? "", { item, removing, placement });
  return Promise.resolve(accepted);
}

/**
 * settle applies a succeeded request. The mock skips the pending states: a
 * placement is placed or gone at once, and an item with placements reads
 * Installed (narrowed) while any of them is.
 */
function settle({ item, removing, placement }: MockRequest): void {
  for (const candidate of item.placements ?? []) {
    if (!placement || candidate.name === placement) {
      candidate.isInstalled = !removing;
      candidate.status = removing ? "NotInstalled" : "Installed";
    }
  }
  const installed = item.placements ? item.placements.some((candidate) => candidate.isInstalled) : !removing;
  item.isInstalled = installed;
  item.isManaged = installed;
  item.status = installed ? "Installed" : "NotInstalled";
}

// Watched operations, for cancelOperation: pending timers, the state last sent,
// and how to settle the watch call.
type Watched = {
  item: MockItem;
  state: string;
  // seq is the last record number sent, as the service numbers them.
  seq: number;
  timers: ReturnType<typeof setTimeout>[];
  settle: () => void;
};
const watched = new Map<string, Watched>();
// Under `?serial`, when the operation working last will have ended.
let serialFreeAt = 0;

function emit(status: OperationStatus): void {
  for (const handler of handlers) {
    handler(status);
  }
}

/**
 * watch replays a sequence through the same callback production uses, so the
 * mock exercises the real routing: nothing is delivered until the UI watches,
 * and a sequence with no terminal record rejects like a premature stream end.
 */
function watch(operationId: string): Promise<void> {
  const request = acceptedOperations.get(operationId);
  if (!request) {
    return Promise.reject(new Error(`unknown operation ${operationId}`));
  }
  acceptedOperations.delete(operationId);
  const { item, removing } = request;
  const events = sequence(item, removing);
  // `?serial`: like the service, one operation works at a time and the rest
  // stay Queued (their first record) until the one before has ended.
  const start = serial() ? Math.max(0, serialFreeAt - Date.now()) : 0;
  const [lastEventDelay, lastPartial] = events[events.length - 1];
  const lastDelay = lastEventDelay + start;
  if (serial()) {
    serialFreeAt = Date.now() + lastDelay;
  }

  return new Promise((resolve, reject) => {
    const entry: Watched = { item, state: "", seq: 0, timers: [], settle: resolve };
    watched.set(operationId, entry);
    for (const [eventDelay, partial] of events) {
      const delay = eventDelay === 0 ? 0 : eventDelay + start;
      entry.timers.push(
        setTimeout(() => {
          const status: OperationStatus = {
            operationId,
            seq: ++entry.seq,
            timestampUtc: new Date().toISOString(),
            itemName: item.itemName,
            displayName: item.displayName,
            state: "",
            message: "",
            requestedBy: MOCK_USER,
            ...partial,
          };
          if (status.state === "Succeeded") {
            settle(request);
          }
          entry.state = status.state;
          emit(status);
        }, delay),
      );
    }
    entry.timers.push(
      setTimeout(() => {
        watched.delete(operationId);
        if (isTerminalState(lastPartial.state ?? "")) {
          resolve();
        } else {
          reject(new Error("operation stream ended before a terminal event"));
        }
      }, lastDelay + 1),
    );
  });
}

/** cancel mirrors the service: accepted until the installer starts, refused after. */
function cancel(operationId: string): Promise<void> {
  const entry = watched.get(operationId);
  if (!entry) {
    return Promise.reject(new Error("operation_not_cancelable: operation can no longer be canceled: it has already finished"));
  }
  if (!["", "Queued", "Downloading"].includes(entry.state)) {
    return Promise.reject(
      new Error(
        `operation_not_cancelable: operation can no longer be canceled: work on ${entry.item.displayName} has already started`,
      ),
    );
  }
  entry.timers.forEach(clearTimeout);
  watched.delete(operationId);
  emit({
    operationId,
    seq: entry.seq + 1,
    timestampUtc: new Date().toISOString(),
    itemName: entry.item.itemName,
    displayName: entry.item.displayName,
    state: "Canceled",
    progressPercent: 0,
    message: "Canceled by user",
    canceledBy: "user",
    requestedBy: MOCK_USER,
  });
  entry.settle();
  return Promise.resolve();
}

export const api: SofCatApi = {
  listOptionalInstalls: () =>
    offline()
      ? Promise.reject(new Error("mock service unavailable (remove ?offline to reconnect)"))
      : new Promise((resolve) => {
          // The list is taken when the request arrives, then answered after
          // `?slowlist=` ms (default 250): the service queues it behind
          // running installs, so a slow list must not hold a button forever.
          const list = items.map(({ mock: _mock, ...item }) => ({
            ...structuredClone(item),
            ...(icons() ? { iconName: "sofcat-icon.png", iconHash: "mock" } : {}),
          }));
          setTimeout(() => resolve(list), slowList());
        }),
  // The real service answers from its cache; the mock has one image to give.
  getItemIcon: async (iconName) => {
    const response = await fetch(`${import.meta.env.BASE_URL}${iconName}`);
    const bytes = new Uint8Array(await response.arrayBuffer());
    return { mime: "image/png", base64: btoa(Array.from(bytes, (byte) => String.fromCharCode(byte)).join("")) };
  },
  installItem: (itemName, placement) => mutate(itemName, false, placement),
  removeItem: (itemName, placement) => mutate(itemName, true, placement),
  watchOperation: (operationId) => watch(operationId),
  cancelOperation: (operationId) => cancel(operationId),
  // Every app closes, after a moment, so the demo shows the offer go through.
  closeBlockingApps: (apps) =>
    new Promise((resolve) => {
      apps.forEach((app) => closedApps.add(app));
      setTimeout(() => resolve([]), 800);
    }),
  // `?store=` picks the fixture store; `?unbranded` keeps its items and drops
  // its branding, so tabs fall back to alphabetical order; `?dialog` opens
  // items in a dialog (branding item_view) and `?progress=button` moves
  // running work into the buttons, either way; `?nav=left` puts the bar
  // down the side and `?categories=list` lists the categories in it;
  // `?scrollbar=slim` gives the content its own thin scrollbar;
  // `?branding=` is a JSON object of any other fields, under those.
  getBranding: () =>
    Promise.resolve({
      ...(unbranded() ? UNBRANDED : store.branding),
      ...brandingOverride(),
      ...(dialogView() ? { itemView: "dialog" } : {}),
      ...(progress() ? { progress: progress() } : {}),
      ...(navPlacement() ? { navPlacement: navPlacement() } : {}),
      ...(categoryFilter() ? { categoryFilter: categoryFilter() } : {}),
      ...(scrollbar() ? { scrollbar: scrollbar() } : {}),
    }),
  openExternal(url) {
    window.open(url, "_blank", "noopener,noreferrer");
    return Promise.resolve();
  },
  onOperationStatus(handler) {
    handlers.push(handler);
  },
};
