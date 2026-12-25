import { input } from "./input";
import { settings } from "./settings";
import { view } from "./view";

window.app = window.app || {};
window.app.fieldTypes = window.app.fieldTypes || {};
window.app.fieldTypes.number = {
    icon: "ri-hashtag",
    label: "Number",
    settings,
    input,
    view,
    onrecordsave: ({ field, payload }) => {
        if (field.relationCount) {
            delete payload[field.name];
        }
    },
    dummyData: (f, forSubmit = false) => {
        if (f.relationCount) {
            return forSubmit ? undefined : 0;
        }
        return 123.456;
    },
};
