import { autocompletion } from "@codemirror/autocomplete";
import { javascript } from "@codemirror/lang-javascript";
import { HighlightStyle, syntaxHighlighting } from "@codemirror/language";
import { EditorState, StateEffect, StateField } from "@codemirror/state";
import { Decoration, EditorView } from "@codemirror/view";
import { tags } from "@lezer/highlight";
import { basicSetup } from "codemirror";
import { cloudCompletion } from "./cloudMethodCompletion.js";

const syntax = syntaxHighlighting(HighlightStyle.define([
    {
        tag: [tags.keyword, tags.modifier, tags.definitionKeyword, tags.controlKeyword, tags.operatorKeyword],
        color: "var(--cm-syntax-keyword)",
    },
    { tag: [tags.string, tags.special(tags.string), tags.regexp], color: "var(--cm-syntax-string)" },
    { tag: [tags.number, tags.bool, tags.null, tags.atom], color: "var(--cm-syntax-literal)" },
    { tag: [tags.lineComment, tags.blockComment, tags.docComment], color: "var(--cm-syntax-comment)" },
    { tag: [tags.function(tags.variableName), tags.function(tags.propertyName)], color: "var(--cm-syntax-function)" },
    { tag: [tags.propertyName, tags.definition(tags.propertyName)], color: "var(--cm-syntax-property)" },
]));

const showSourceError = StateEffect.define();
const sourceErrorLine = StateField.define({
    create: () => Decoration.none,
    update(lines, transaction) {
        const error = transaction.effects.find((effect) => effect.is(showSourceError));
        if (error) return Decoration.set([Decoration.line({ class: "cm-source-error-line" }).range(error.value)]);
        return transaction.docChanged ? Decoration.none : lines;
    },
    provide: (field) => EditorView.decorations.from(field),
});

const theme = EditorView.theme({
    "&": { color: "var(--cm-text)", backgroundColor: "var(--cm-code-surface)", fontSize: "13px" },
    ".cm-scroller": {
        fontFamily: "var(--monospaceFontFamily)",
        lineHeight: "22px",
        minHeight: "205px",
        maxHeight: "520px",
    },
    ".cm-content": { caretColor: "var(--cm-text)", padding: "10px 0" },
    ".cm-line": { padding: "0 10px" },
    ".cm-gutters": {
        color: "var(--cm-muted-text)",
        background: "var(--cm-subtle)",
        borderRight: "1px solid var(--cm-border)",
    },
    ".cm-lineNumbers .cm-gutterElement": { minWidth: "34px" },
    ".cm-activeLine, .cm-activeLineGutter": { backgroundColor: "var(--cm-soft)" },
    ".cm-cursor": { borderLeftColor: "var(--cm-text)" },
    "&.cm-focused": { outline: "2px solid var(--cm-accent)", outlineOffset: "-2px" },
    "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection": {
        background: "var(--cm-selection)",
    },
    ".cm-tooltip": {
        color: "var(--cm-text)",
        backgroundColor: "var(--cm-code-surface)",
        borderColor: "var(--cm-control-border)",
        borderRadius: "6px",
    },
    ".cm-tooltip-autocomplete ul li[aria-selected]": { color: "var(--cm-text)", background: "var(--cm-selection)" },
    ".cm-completionDetail": { color: "var(--cm-muted-text)" },
    ".cm-matchingBracket": { color: "var(--cm-text)", backgroundColor: "var(--cm-selection)" },
    "&.cm-editor .cm-line.cm-source-error-line": { backgroundColor: "var(--cm-failed-bg)" },
});

export function mountCloudEditor(parent, value, update, getConfig) {
    let syncing = false;
    const view = new EditorView({
        doc: value(),
        parent,
        extensions: [
            basicSetup,
            theme,
            syntax,
            javascript(),
            sourceErrorLine,
            autocompletion({ override: [cloudCompletion(getConfig)], defaultKeymap: true }),
            EditorState.tabSize.of(4),
            EditorView.contentAttributes.of({ "aria-label": "方法源码", "aria-multiline": "true" }),
            EditorView.updateListener.of((event) => {
                if (event.docChanged && !syncing) update(event.state.doc.toString());
            }),
        ],
    });
    const sourceWatcher = watch(value, (source) => {
        if (view.state.doc.toString() === source) return;
        syncing = true;
        try {
            view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: source } });
        } finally {
            syncing = false;
        }
    });
    return {
        focus(location) {
            if (location?.line > 0 && location.line <= view.state.doc.lines) {
                const line = view.state.doc.line(location.line);
                const position = Math.min(line.to, line.from + Math.max(0, (location.column || 1) - 1));
                view.dispatch({
                    selection: { anchor: position },
                    effects: [showSourceError.of(line.from), EditorView.scrollIntoView(position, { y: "center" })],
                });
            }
            view.focus();
        },
        destroy() {
            sourceWatcher.unwatch();
            view.destroy();
        },
    };
}
