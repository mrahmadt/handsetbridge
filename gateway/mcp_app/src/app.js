import {
  App,
  PostMessageTransport,
  applyDocumentTheme,
  applyHostStyleVariables,
} from "@modelcontextprotocol/ext-apps";

const app = new App({ name: "HandsetBridge Conversation Excerpt", version: "1.0.0" });
const status = document.querySelector("#status");
const results = document.querySelector("#results");
let searchQuery = "";

function node(tag, value = "", className = "") {
  const element = document.createElement(tag);
  element.className = className;
  element.textContent = value;
  return element;
}

function setStatus(message) {
  status.textContent = message;
}

function formatTime(raw) {
  const date = new Date(raw);
  if (Number.isNaN(date.valueOf())) return raw || "Time unavailable";
  return new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" }).format(date);
}

function appendHighlightedText(target, text, query) {
  const normalized = query.trim().toLocaleLowerCase();
  const source = String(text ?? "");
  if (!normalized) {
    target.append(document.createTextNode(source));
    return;
  }
  const folded = source.toLocaleLowerCase();
  let cursor = 0;
  let index = folded.indexOf(normalized);
  while (index !== -1) {
    target.append(document.createTextNode(source.slice(cursor, index)));
    const mark = node("mark", source.slice(index, index + normalized.length));
    target.append(mark);
    cursor = index + normalized.length;
    index = folded.indexOf(normalized, cursor);
  }
  target.append(document.createTextNode(source.slice(cursor)));
}

function renderMessage(message, isMatch = false) {
  const outgoing = message.direction === "outgoing";
  const article = node("article", "", `message${outgoing ? " outgoing" : ""}${isMatch ? " match" : ""}`);
  if (isMatch) article.append(node("p", "Search match", "message-label"));
  const body = node("p", "", "message-body");
  if (message.body) appendHighlightedText(body, message.body, isMatch ? searchQuery : "");
  else body.textContent = "Message body unavailable.";
  article.append(body);
  article.append(node("p", `${formatTime(message.occurred_at)} · ${outgoing ? "Outgoing" : "Incoming"}`, "stamp"));
  return article;
}

function readNearbyMessages(match, container, button) {
  button.disabled = true;
  button.textContent = "Loading nearby messages…";
  const timestamp = Date.parse(match.occurred_at);
  const args = { conversation_id: match.conversation_id, limit: 200 };
  if (Number.isFinite(timestamp)) {
    args.after = new Date(timestamp - 12 * 60 * 60 * 1000).toISOString();
    args.before = new Date(timestamp + 12 * 60 * 60 * 1000).toISOString();
  }
  app.callServerTool({ name: "handsetbridge_read_messages", arguments: args })
    .then(result => {
      if (result.isError) throw new Error("The conversation could not be read.");
      const items = result.structuredContent?.items;
      if (!Array.isArray(items)) throw new Error("The read tool returned no message page.");
      const matchIndex = items.findIndex(item => item.message_id === match.message_id);
      container.replaceChildren(node("h3", "Nearby messages"));
      if (matchIndex < 0) {
        container.append(node("p", "This page did not include the search match. The matching message remains shown above.", "nearby-note"));
      } else {
        const nearby = node("div", "", "messages");
        const start = Math.max(0, matchIndex - 1);
        const end = Math.min(items.length, matchIndex + 2);
        for (let index = start; index < end; index++) {
          nearby.append(renderMessage(items[index], items[index].message_id === match.message_id));
        }
        container.append(nearby);
      }
      container.hidden = false;
      container.dataset.loaded = "true";
      button.textContent = "Hide nearby messages";
      button.setAttribute("aria-expanded", "true");
    })
    .catch(() => {
      const error = node("p", "Could not load nearby messages. Check the app’s read permission and try again.", "nearby-note");
      error.setAttribute("role", "alert");
      container.replaceChildren(node("h3", "Nearby messages"), error);
      container.hidden = false;
      button.textContent = "Retry nearby messages";
      button.setAttribute("aria-expanded", "true");
    })
    .finally(() => { button.disabled = false; });
}

function renderConversation(group) {
  const thread = node("article", "", "thread");
  const header = node("header", "", "thread-head");
  const identity = node("div");
  identity.append(node("h2", group.contactName || group.address || "Address unavailable", "thread-address"));
  const details = [
    group.contactName && group.address,
    `Phone ${group.deviceID || "unavailable"}`,
    `SIM ${group.simID || "unknown"}`,
  ].filter(Boolean).join(" · ");
  identity.append(node("p", details, "thread-meta"));
  header.append(identity, node("span", `${group.messages.length} ${group.messages.length === 1 ? "match" : "matches"}`, "match-count"));
  thread.append(header);

  const messageList = node("div", "", "messages");
  for (const message of group.messages) {
    const match = node("div", "", "match-result");
    match.append(renderMessage(message, true));
    const contextButton = node("button", "Show nearby messages");
    contextButton.type = "button";
    contextButton.setAttribute("aria-expanded", "false");
    contextButton.setAttribute("aria-label", `Show nearby messages around ${formatTime(message.occurred_at)}`);
    const context = node("section", "", "nearby");
    context.hidden = true;
    contextButton.addEventListener("click", () => {
      if (!context.hidden) {
        context.hidden = true;
        contextButton.textContent = "Show nearby messages";
        contextButton.setAttribute("aria-expanded", "false");
      } else if (context.dataset.loaded === "true") {
        context.hidden = false;
        contextButton.textContent = "Hide nearby messages";
        contextButton.setAttribute("aria-expanded", "true");
      } else {
        readNearbyMessages(message, context, contextButton);
      }
    });
    match.append(contextButton, context);
    messageList.append(match);
  }
  thread.append(messageList);

  const footer = node("footer", "", "thread-foot");
  footer.append(node("p", "Messages are shown oldest to newest when context is opened."));
  thread.append(footer);
  return thread;
}

function renderSearchResult(result) {
  results.replaceChildren();
  if (result?.isError) {
    setStatus("The SMS search failed. Check the search tool’s permission and retry.");
    return;
  }
  const items = result?.structuredContent?.items;
  if (!Array.isArray(items)) {
    setStatus("Structured search results are unavailable. Use the regular MCP tool result in the conversation.");
    return;
  }
  if (items.length === 0) {
    setStatus("No messages matched this search in the selected scope.");
    return;
  }
  const groups = new Map();
  for (const item of items) {
    const key = [item.device_id, item.sim_id ?? "", item.conversation_id].join("\u0000");
    if (!groups.has(key)) {
      groups.set(key, {
        address: item.address_original,
        contactName: item.contact_name,
        deviceID: item.device_id,
        simID: item.sim_id,
        messages: [],
      });
    }
    groups.get(key).messages.push(item);
  }
  for (const group of groups.values()) {
    group.messages.sort((left, right) => Date.parse(left.occurred_at) - Date.parse(right.occurred_at));
  }
  const summary = node("div", "", "search-summary");
  summary.append(node("strong", `${items.length} ${items.length === 1 ? "match" : "matches"} in this page`));
  if (searchQuery) summary.append(node("span", `for “${searchQuery}”`, "search-query"));
  results.append(summary, ...Array.from(groups.values(), renderConversation));
  setStatus("");
}

app.ontoolinput = params => {
  const args = params.arguments || {};
  searchQuery = typeof args.query === "string" ? args.query : "";
  setStatus("Searching authorized SMS messages…");
};
app.ontoolresult = renderSearchResult;
app.onhostcontextchanged = context => {
  if (context.theme) applyDocumentTheme(context.theme);
  if (context.styles?.variables) applyHostStyleVariables(context.styles.variables);
};
app.onteardown = async () => ({});

async function connectApp() {
  try {
    await app.connect(new PostMessageTransport());
  } catch {
    setStatus("This MCP host could not open the app. Use the regular search result in the conversation.");
  }
}

void connectApp();
