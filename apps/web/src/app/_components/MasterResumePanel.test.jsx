import { afterEach, beforeEach, expect, test } from "bun:test";
import React, { act } from "react";
import { Window } from "happy-dom";

const browser = new Window({ url: "http://localhost:3000" });
globalThis.window = browser;
globalThis.document = browser.document;
globalThis.HTMLElement = browser.HTMLElement;
globalThis.HTMLInputElement = browser.HTMLInputElement;
globalThis.HTMLTextAreaElement = browser.HTMLTextAreaElement;
globalThis.Event = browser.Event;
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

const { createRoot } = await import("react-dom/client");
const { MasterResumePanel } = await import("./MasterResumePanel");
const { ResumeStaleError } = await import("../../lib/api");

let root;
let container;
let loadMaster;
let extract;
let save;
let savedStamps;
let extracted;

const sections = {
  summary: "Built reliable APIs.",
  experience: [{ title: "Engineer", subtitle: "Acme", dates: "2024", details: ["Shipped services"] }],
  education: [],
  projects: [],
  skills: ["Go", "SQL"],
  certifications: [],
  other: ["# Hobbies", "Chess"],
};

function master(stamp, value = sections) {
  return { sections: value, updated_at: stamp };
}

function button(label) {
  return [...container.querySelectorAll("button")].find((item) => item.textContent.trim() === label);
}

async function click(label) {
  const target = button(label);
  expect(target).not.toBeUndefined();
  await act(async () => target.click());
}

async function setValue(id, value) {
  const field = container.querySelector(`#${id}`);
  expect(field).not.toBeNull();
  const prototype = field.tagName === "TEXTAREA"
    ? browser.HTMLTextAreaElement.prototype
    : browser.HTMLInputElement.prototype;
  await act(async () => {
    Object.getOwnPropertyDescriptor(prototype, "value").set.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  savedStamps = [];
  extracted = [];
  loadMaster = async () => null;
  extract = async (input) => { extracted.push(input); return sections; };
  save = async (value, stamp) => { savedStamps.push(stamp); return master("stamp-2", value); };
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

async function render() {
  await act(async () => {
    root.render(<MasterResumePanel onExtract={extract} onLoadMaster={loadMaster} onSave={save} />);
  });
}

test("preview shows editable sections, unplaced text and honest offline wording", async () => {
  await render();
  expect(container.textContent).toMatch(/deterministic and offline/i);
  expect(container.textContent).toMatch(/nothing is stored until you confirm/i);
  expect(container.textContent).toMatch(/PDF and DOCX files\s+are not supported/i);
  expect(container.textContent).toMatch(/No master has been saved yet/i);

  await setValue("resume-text", "Summary\nBuilt reliable APIs.\n\n# Hobbies\nChess");
  await click("Preview extraction");

  expect(extracted).toEqual([{ text: "Summary\nBuilt reliable APIs.\n\n# Hobbies\nChess" }]);
  expect(container.querySelector("#resume-summary").value).toBe("Built reliable APIs.");
  expect(container.querySelector("#resume-experience-title-0").value).toBe("Engineer");
  expect(container.querySelector("#resume-experience-details-0").value).toBe("Shipped services");
  expect(container.querySelector("#resume-skills").value).toBe("Go\nSQL");
  expect(container.querySelector("#resume-other").value).toBe("# Hobbies\nChess");
  expect(container.textContent).toMatch(/Preview only\. Nothing has been saved/i);
  expect(savedStamps).toEqual([]);
});

test("saving requires a second explicit confirmation with the fresh stamp", async () => {
  loadMaster = async () => master("stamp-1");
  await render();
  expect(container.textContent).toMatch(/updated stamp-1/i);

  await click("Edit saved master");
  await setValue("resume-summary", "Corrected summary");
  expect(savedStamps).toEqual([]);
  expect(button("Confirm save")).toBeUndefined();

  await click("Review & confirm");
  expect(button("Confirm save")).not.toBeUndefined();
  expect(savedStamps).toEqual([]);

  await click("Confirm save");
  expect(savedStamps).toEqual(["stamp-1"]);
  expect(container.textContent).toMatch(/Master résumé saved/i);
  expect(container.querySelector("#resume-summary").value).toBe("Corrected summary");
});

test("a stale 409 is not retried until the master is reloaded with a fresh stamp", async () => {
  let loads = 0;
  loadMaster = async () => {
    loads++;
    return master(loads === 1 ? "stamp-1" : "stamp-2");
  };
  save = async (value, stamp) => {
    savedStamps.push(stamp);
    if (savedStamps.length === 1) throw new ResumeStaleError();
    return master("stamp-2", value);
  };
  await render();

  await click("Edit saved master");
  await click("Review & confirm");
  await click("Confirm save");

  expect(savedStamps).toEqual(["stamp-1"]);
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/changed since/i);
  expect(button("Confirm save")).toBeUndefined();
  const reload = button("Reload master and review again");
  expect(reload).not.toBeUndefined();

  await act(async () => reload.click());
  expect(loads).toBe(2);
  expect(container.textContent).toMatch(/updated stamp-2/i);
  await click("Review & confirm");
  await click("Confirm save");
  expect(savedStamps).toEqual(["stamp-1", "stamp-2"]);
  expect(container.textContent).toMatch(/Master résumé saved/i);
});

test("a disallowed file is rejected before extraction", async () => {
  await render();
  const input = container.querySelector("#resume-file");
  const file = new browser.File(["binary"], "cv.pdf", { type: "application/pdf" });
  await act(async () => {
    Object.defineProperty(input, "files", { value: [file], configurable: true });
    input.dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(container.querySelector('[role="alert"]').textContent).toMatch(/Only \.txt and \.md/);
  expect(extracted).toEqual([]);
});
