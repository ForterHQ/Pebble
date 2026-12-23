import { nextSelectOptionCode, selectOptionIssue, selectOptionLabel } from "./options";

const valueTypes = [{ value: "int", label: "Int" }, { value: "text", label: "Text" }];

export function settings(props) {
    const field = props.field;

    const id = "select_" + app.utils.randomString();
    const mode = () => (field.maxSelect > 1 ? "multiple" : "single");
    const fixed = () => !!field.system;
    const path = (key) => `fields.${props.fieldIndex}.${key}`;
    const original = () => props.originalField?.valueType === field.valueType ? props.originalField : undefined;
    const clearOptionsError = () => app.utils.deleteByPath(app.store.errors, path("options"));
    const fieldErrors = () => app.store.errors?.fields?.[props.fieldIndex];
    const optionsError = () => fieldErrors()?.options;
    const valueTypeError = () => fieldErrors()?.valueType?.message;
    const issue = (index) =>
        field.options[index]
            ? selectOptionIssue(field, original(), index) || optionsError()?.[index]?.code?.message
            : "";
    const typeLabel = () => valueTypes.find(({ value }) => value === field.valueType)?.label;
    const summary = () =>
        field.options.slice(0, field.options.length > 2 ? 1 : 2)
            .map((option) => selectOptionLabel(option) || "未填写").join(" · ");
    const extraCount = () => field.options.length > 2 ? `+${field.options.length - 1} 项` : "";
    const drafts = new Map();
    const newOptions = new WeakSet();
    const isSavedOption = (option) =>
        !newOptions.has(option.__raw ?? option)
        && original()?.options?.some((old) => old.code === option.code);

    const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)");
    let summaryAnimation;
    let summaryResize;

    function stopSummaryScroll() {
        summaryAnimation?.cancel();
        summaryAnimation = undefined;
    }

    function replaySummary() {
        stopSummaryScroll();
        summaryWindow.scrollLeft = 0;
        const distance = summaryText.offsetWidth - summaryWindow.clientWidth;
        if (distance <= 1 || reducedMotion.matches || dropdown.matches(":popover-open")) {
            return;
        }

        const pause = 750;
        const travel = Math.max(900, distance * 16);
        const duration = pause + travel + pause + 350;
        summaryAnimation = summaryText.animate([
            { transform: "translateX(0)", offset: 0 },
            { transform: "translateX(0)", offset: pause / duration },
            { transform: `translateX(-${distance}px)`, offset: (pause + travel) / duration },
            { transform: `translateX(-${distance}px)`, offset: (pause + travel + pause) / duration },
            { transform: "translateX(0)", offset: 1 },
        ], { duration });
    }

    function switchType(type) {
        drafts.set(field.valueType, field.options);
        field.valueType = type;
        field.options = drafts.get(type) ?? [];
        field.nextCode = original()?.nextCode;
        clearOptionsError();
        app.utils.deleteByPath(app.store.errors, path("valueType"));
    }

    function move(index, offset) {
        const options = field.options.slice();
        const [option] = options.splice(index, 1);
        options.splice(index + offset, 0, option);
        field.options = options;
        clearOptionsError();
        requestAnimationFrame(() => {
            const row = dropdown.querySelectorAll(".select-option-row")[index + offset];
            const button = row?.querySelector(offset < 0 ? ".move-up" : ".move-down");
            (button?.disabled ? row?.querySelector(".move-up:not(:disabled), .move-down:not(:disabled)") : button)
                ?.focus();
        });
    }

    function optionRow(option, index) {
        const number = index + 1;
        const errorId = id + "_error_" + number;
        return t.div(
            { className: "select-option-row" },
            t.input({
                type: "text",
                className: () => issue(index) ? "error" : "",
                inputMode: () => field.valueType === "int" ? "numeric" : "text",
                ariaLabel: `第 ${number} 项的值`,
                ariaInvalid: () => issue(index) ? "true" : null,
                "html-aria-describedby": errorId,
                placeholder: "选项值",
                disabled: () => fixed() || !!isSavedOption(option),
                value: () => option.code ?? "",
                oninput: (event) => {
                    const value = event.target.value;
                    const integer = Number(value);
                    option.code = field.valueType === "int" && /^\d+$/.test(value) && Number.isSafeInteger(integer)
                        ? integer
                        : value;
                    clearOptionsError();
                },
            }),
            t.input({
                type: "text",
                ariaLabel: `第 ${number} 项的备注`,
                placeholder: "备注（选填）",
                disabled: fixed,
                value: () => option.note ?? "",
                oninput: (event) => {
                    option.note = event.target.value;
                },
            }),
            t.div(
                { className: "select-option-actions", hidden: fixed },
                t.button({
                    type: "button",
                    className: "btn sm transparent move-up",
                    title: "上移选项",
                    ariaLabel: `上移第 ${number} 项`,
                    disabled: index === 0,
                    onclick: () => move(index, -1),
                }, t.i({ className: "ri-arrow-up-line", ariaHidden: true })),
                t.button({
                    type: "button",
                    className: "btn sm transparent move-down",
                    title: "下移选项",
                    ariaLabel: `下移第 ${number} 项`,
                    disabled: () => index >= field.options.length - 1,
                    onclick: () => move(index, 1),
                }, t.i({ className: "ri-arrow-down-line", ariaHidden: true })),
                t.button({
                    type: "button",
                    className: "btn sm transparent",
                    title: "删除选项",
                    ariaLabel: `删除第 ${number} 项`,
                    onclick: () => {
                        field.options.splice(index, 1);
                        clearOptionsError();
                    },
                }, t.i({ className: "ri-delete-bin-line", ariaHidden: true })),
            ),
            t.div(
                { id: errorId, className: "select-option-error txt-danger", hidden: () => !issue(index) },
                () => issue(index) || "",
            ),
        );
    }

    const addOption = t.button(
        {
            type: "button",
            className: "btn sm outline",
            hidden: fixed,
            onclick: () => {
                const option = { code: nextSelectOptionCode(field, original()), note: "" };
                newOptions.add(option);
                field.options.push(option);
                clearOptionsError();
                requestAnimationFrame(() => {
                    if (
                        !dropdown.matches(":popover-open")
                        || ![addOption, document.body].includes(document.activeElement)
                    ) {
                        return;
                    }
                    const row = dropdown.querySelector(".select-option-row:last-child");
                    row?.scrollIntoView({ block: "nearest" });
                    row?.querySelector("input")?.focus({ preventScroll: true });
                });
            },
        },
        t.i({ className: "ri-add-line", ariaHidden: true }),
        "添加选项",
    );
    const dropdown = t.div(
        {
            id: id + "_options",
            className: "dropdown field-select-choices-dropdown",
            popover: "auto",
            "html-role": "dialog",
            ariaLabel: "Select 值类型和选项",
            onbeforetoggle: (event) => {
                const open = event.newState === "open";
                trigger.setAttribute("aria-expanded", String(open));
                if (open) {
                    stopSummaryScroll();
                }
            },
            onclick: (event) => event.stopPropagation(),
        },
        t.div(
            { className: "select-type-setting" },
            t.span(null, "值类型"),
            t.div(
                { className: "select-value-types", role: "radiogroup", ariaLabel: "值类型" },
                valueTypes.map(({ value, label }) =>
                    t.label(
                        null,
                        t.input({
                            type: "radio",
                            name: () => path("valueType"),
                            value,
                            checked: () => field.valueType === value,
                            disabled: fixed,
                            onchange: (event) => {
                                if (event.target.checked && field.valueType !== value) {
                                    switchType(value);
                                }
                            },
                        }),
                        t.span(null, label),
                    )
                ),
            ),
        ),
        t.div({
            className: "select-option-error txt-danger",
            role: "alert",
            hidden: () => !valueTypeError(),
            textContent: () => valueTypeError() || "",
        }),
        t.div(
            {
                className: "alert warning select-type-warning",
                role: "status",
                hidden: () => !props.originalField || props.originalField.valueType === field.valueType,
            },
            "保存后会清空已有记录在此字段中的值。",
        ),
        t.div({
            className: "select-option-error txt-danger",
            role: "alert",
            hidden: () => !optionsError()?.message,
            textContent: () => optionsError()?.message || "",
        }),
        t.div({ className: "field-help m-t-0", hidden: () => field.options.length > 0 }, "暂无选项"),
        t.div(
            { className: "select-option-list", hidden: () => !field.options.length },
            () => field.options.map(optionRow),
        ),
        addOption,
    );
    const summaryText = t.span(
        { className: () => field.options.length ? "select-options-summary" : "placeholder" },
        () => summary() || "添加选项",
    );
    const summaryWindow = t.span(
        {
            className: "select-options-window",
            onmount: () => {
                summaryResize = new ResizeObserver(replaySummary);
                summaryResize.observe(summaryWindow);
                summaryResize.observe(summaryText);
                reducedMotion.addEventListener("change", replaySummary);
            },
            onunmount: () => {
                summaryResize?.disconnect();
                reducedMotion.removeEventListener("change", replaySummary);
                stopSummaryScroll();
            },
            onpointerdown: stopSummaryScroll,
        },
        summaryText,
    );
    const trigger = t.button(
        {
            type: "button",
            name: () => path("options"),
            className: () =>
                `selected-container select-options-trigger ${
                    valueTypeError() || optionsError() || field.options.some((_, index) => issue(index)) ? "error" : ""
                }`,
            ariaLabel: () =>
                `${typeLabel()} · ${field.options.length ? `编辑 ${field.options.length} 项` : "添加选项"}`,
            ariaHasPopup: "dialog",
            ariaExpanded: "false",
            "html-aria-controls": id + "_options",
            popoverTargetElement: dropdown,
            title: () => [typeLabel(), summary() || "添加选项", extraCount()].filter(Boolean).join(" · "),
            onclick: (event) => event.stopPropagation(),
            onpointerenter: (event) => {
                if (event.pointerType === "mouse") {
                    replaySummary();
                }
            },
            onfocus: (event) => {
                if (event.target.matches(":focus-visible")) {
                    replaySummary();
                }
            },
        },
        t.span({ className: "select-options-type" }, typeLabel),
        summaryWindow,
        t.span(
            { className: "select-options-count", hidden: () => !extraCount() },
            extraCount,
        ),
    );

    return app.components.fieldSettings(props, {
        header: [
            t.div(
                { className: "header-select field-select-choices-input" },
                t.div({ className: "input select single" }, trigger, dropdown),
            ),
            t.div(
                { className: "field header-select single-multiple-select" },
                app.components.select({
                    disabled: fixed,
                    required: true,
                    options: [{ value: "single", label: "单选" }, { value: "multiple", label: "多选" }],
                    value: mode,
                    onchange: ([option]) => {
                        field.maxSelect = option?.value === "multiple" ? Math.max(2, field.options.length) : 1;
                    },
                }),
            ),
        ],
        content: () =>
            t.div(
                { className: "grid sm" },
                t.div(
                    { className: "col-sm-12 field", hidden: () => mode() === "single" },
                    t.label({ htmlFor: id + "_max" }, "最多选择数量"),
                    t.input({
                        id: id + "_max",
                        type: "number",
                        min: 2,
                        step: 1,
                        name: () => path("maxSelect"),
                        value: () => field.maxSelect || 2,
                        onchange: (event) => {
                            field.maxSelect = Math.max(2, Number(event.target.value) || 2);
                        },
                    }),
                ),
                t.div(
                    { className: "col-sm-12 field" },
                    t.label({ htmlFor: id + "_help" }, "帮助文本"),
                    t.input({
                        id: id + "_help",
                        type: "text",
                        name: () => path("help"),
                        value: () => field.help || "",
                        oninput: (event) => {
                            field.help = event.target.value;
                        },
                    }),
                ),
            ),
        footer: () => [
            t.div(
                { className: "field" },
                t.input({
                    className: "sm",
                    type: "checkbox",
                    id: id + "_required",
                    name: () => path("required"),
                    checked: () => !!field.required,
                    disabled: fixed,
                    onchange: (event) => {
                        field.required = event.target.checked;
                        clearOptionsError();
                    },
                }),
                t.label({ htmlFor: id + "_required" }, t.span({ className: "txt" }, "必填")),
            ),
        ],
    });
}
