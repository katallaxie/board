const base = new URL(".", window.location.href).pathname;
const endpoint = (path) => base + path.replace(/^\/+/, "");
const channelsNode = document.querySelector("#channels");
const threadsNode = document.querySelector("#threads");
const tasksNode = document.querySelector("#task-board");
const titleNode = document.querySelector("#channel-title");
const noticeNode = document.querySelector("#notice");
const connectionNode = document.querySelector("#connection");
const postChannelNode = document.querySelector("#post-channel");
const postTextNode = document.querySelector("#post-text");
const postButton = document.querySelector("#compose button");
let channels = [];
let selectedChannel = "";
let loadSequence = 0;
let refreshTimer;

async function api(path, options) {
  const response = await fetch(endpoint(path), options);
  const contentType = response.headers.get("content-type") || "";
  const body = contentType.includes("application/json") ? await response.json() : null;
  if (!response.ok) throw new Error(body?.error?.message || response.statusText || "request failed");
  return body;
}

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

function setNotice(message) {
  noticeNode.textContent = message || "";
  noticeNode.hidden = !message;
}

function setConnection(state, text) {
  connectionNode.className = `connection ${state}`;
  connectionNode.lastChild.textContent = text;
}

function selectedName() {
  return selectedChannel || "All channels";
}

function renderChannels() {
  channelsNode.replaceChildren();
  const all = element("button", `channel-button${selectedChannel ? "" : " active"}`, "All channels");
  all.type = "button";
  all.addEventListener("click", () => chooseChannel(""));
  channelsNode.append(all);
  for (const channel of channels) {
    const button = element("button", `channel-button${selectedChannel === channel.path ? " active" : ""}`);
    button.type = "button";
    button.append(element("span", "", channel.path));
    if (channel.threads !== undefined && channel.threads !== null) {
      button.append(element("span", "channel-count", String(channel.threads)));
    }
    button.addEventListener("click", () => chooseChannel(channel.path));
    channelsNode.append(button);
  }
}

function chooseChannel(path) {
  selectedChannel = path;
  renderChannels();
  updateChannelHeading();
  loadBoard();
}

function updateChannelHeading() {
  titleNode.textContent = selectedName();
  postChannelNode.textContent = selectedChannel ? `Posting to ${selectedChannel}` : "Choose a channel to post";
  postButton.disabled = !selectedChannel;
}

function authorName(message) {
  return message.author?.name || message.author?.handle || message.by?.profile || message.by?.id || "board";
}

function dateText(value) {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" }).format(date);
}

function renderMessage(message, reply) {
  const article = element("article", reply ? "reply" : "thread");
  const head = element("div", "thread-head");
  const name = authorName(message);
  head.append(element("span", "avatar", (name[0] || "b").toUpperCase()));
  head.append(element("span", "author", name));
  head.append(element("time", "when", dateText(message.createdAt)));
  article.append(head);
  article.append(element("p", "thread-text", message.deleted ? "Message deleted" : message.text || ""));
  if (!reply) {
    const labels = Object.entries(message.labels || {});
    if (labels.length) {
      const row = element("div", "thread-meta");
      for (const [key, value] of labels.slice(0, 8)) row.append(element("span", "pill", `${key}=${value}`));
      article.append(row);
    }
  }
  return article;
}

async function loadThreads(sequence) {
  const query = new URLSearchParams({ limit: "30" });
  if (selectedChannel) query.set("channel", selectedChannel);
  const page = await api(`/threads?${query}`);
  if (sequence !== loadSequence) return;
  const summaries = page.threads || [];
  if (summaries.length === 0) {
    threadsNode.replaceChildren(element("div", "empty", selectedChannel ? "No threads in this channel yet." : "No threads on this board yet."));
    return;
  }
  const details = await Promise.all(summaries.map(async (summary) => {
    const id = summary.message?.id;
    if (!id) return null;
    try {
      return await api(`/messages/${encodeURIComponent(id)}`);
    } catch {
      return { message: summary.message, replies: [] };
    }
  }));
  if (sequence !== loadSequence) return;
  const fragment = document.createDocumentFragment();
  for (const thread of details) {
    if (!thread?.message) continue;
    const node = renderMessage(thread.message, false);
    if (thread.replies?.length) {
      const replies = element("div", "reply-list");
      for (const reply of thread.replies) replies.append(renderMessage(reply, true));
      node.append(replies);
    }
    fragment.append(node);
  }
  threadsNode.replaceChildren(fragment);
}

const taskStates = [
  ["ready", "Ready"], ["claimed", "Claimed"], ["waiting", "Waiting"],
  ["blocked", "Blocked"], ["completed", "Completed"], ["failed", "Failed"], ["canceled", "Canceled"],
];

async function loadTasks(sequence) {
  const query = new URLSearchParams({ limit: "100" });
  if (selectedChannel) query.set("channel", selectedChannel);
  const result = await api(`/tasks?${query}`);
  if (sequence !== loadSequence) return;
  const tasks = result.tasks || [];
  document.querySelector("#task-count").textContent = String(tasks.length);
  tasksNode.replaceChildren();
  for (const [state, label] of taskStates) {
    const items = tasks.filter((item) => item.message?.task?.state === state);
    if (!items.length) continue;
    const column = element("section", `task-column state-${state}`);
    const heading = element("h3", "column-title");
    heading.append(element("i", "state-dot"), document.createTextNode(label), element("span", "channel-count", String(items.length)));
    column.append(heading);
    for (const item of items) {
      const card = element("article", "task-card");
      card.append(element("p", "", item.message.text || "Untitled task"));
      const task = item.message.task;
      const by = task.for || task.owner || task.by;
      if (by) card.append(element("small", "", `for ${by}`));
      const labels = Object.entries(item.message.labels || {}).filter(([key]) => !key.startsWith("board."));
      if (labels.length) {
        const row = element("div", "task-labels");
        for (const [key, value] of labels.slice(0, 4)) row.append(element("span", "pill", `${key}=${value}`));
        card.append(row);
      }
      column.append(card);
    }
    tasksNode.append(column);
  }
  if (!tasks.length) tasksNode.append(element("div", "empty", "No tasks here."));
}

async function loadBoard() {
  const sequence = ++loadSequence;
  setNotice("");
  updateChannelHeading();
  try {
    const requests = [loadThreads(sequence), loadTasks(sequence)];
    await Promise.all(requests);
    if (sequence === loadSequence) document.querySelector("#updated").textContent = `Updated ${dateText(new Date().toISOString())}`;
  } catch (error) {
    if (sequence === loadSequence) setNotice(error.message);
  }
}

async function loadChannels() {
  const result = await api("/channels?limit=200");
  channels = result.channels || [];
  if (selectedChannel && !channels.some((channel) => channel.path === selectedChannel)) selectedChannel = "";
  renderChannels();
  updateChannelHeading();
}

async function refresh() {
  try {
    await loadChannels();
  } catch (error) {
    setNotice(error.message);
  }
  await loadBoard();
}

function scheduleRefresh() {
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(() => refresh(), 180);
}

async function connectEvents() {
  if (!("EventSource" in window)) {
    setConnection("error", "live updates unavailable");
    return;
  }
  try {
    const head = await api("/events?last=1&all=true");
    const source = new EventSource(endpoint(`/events?after=${encodeURIComponent(head.cursor || "")}&all=true`));
    source.addEventListener("open", () => setConnection("live", "live updates"));
    source.addEventListener("error", () => setConnection("error", "reconnecting"));
    source.addEventListener("board", scheduleRefresh);
  } catch {
    setConnection("error", "live updates unavailable");
  }
}

document.querySelector("#refresh").addEventListener("click", refresh);
document.querySelector("#compose").addEventListener("submit", async (event) => {
  event.preventDefault();
  if (!selectedChannel || !postTextNode.value.trim()) return;
  postButton.disabled = true;
  try {
    await api("/messages", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ channel: selectedChannel, text: postTextNode.value }),
    });
    postTextNode.value = "";
    await refresh();
  } catch (error) {
    setNotice(error.message);
  } finally {
    postButton.disabled = !selectedChannel;
  }
});

refresh().then(connectEvents);
setInterval(() => refresh(), 30000);
