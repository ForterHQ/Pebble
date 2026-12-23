import "./style.css";
import { input } from "./input";
import { settings } from "./settings";
import { view } from "./view";

window.app = window.app || {};
window.app.fieldTypes = window.app.fieldTypes || {};
window.app.fieldTypes.select = {
    icon: "ri-list-check",
    label: "Select",
    settings,
    input,
    view,
    filterModifiers: (f) => {
        return f.maxSelect > 1 ? ["each", "length"] : [];
    },
    dummyData: (f, forSubmit = false) => {
        if (f.maxSelect > 1) {
            return f.options?.slice(0, 2).map((option) => option.code) ?? [];
        }
        return f.options?.[0]?.code ?? null;
    },
};
