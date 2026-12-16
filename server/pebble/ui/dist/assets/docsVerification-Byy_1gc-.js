import{t as e}from"./index-CHpmC0Ue.js";function n(n){let a=[{title:`申请邮箱验证`,content:r},{title:`确认邮箱验证`,content:i}],o=store({activeActionIndex:0});return t.div({pbEvent:`apiPreviewVerification`,className:`content`},t.p(null,`发送${n.name}账号验证申请。`),e([{label:`申请邮箱验证`,method:`POST`,path:`/api/collections/${n.name}/request-verification`,body:{email:`test@example.com`}},{label:`用邮件中的令牌确认验证`,method:`POST`,path:`/api/collections/${n.name}/confirm-verification`,body:{token:`EMAIL_TOKEN`}}]),t.nav({className:`btns m-t-base m-b-sm`},()=>a.map((e,n)=>t.button({type:`button`,className:()=>`btn sm expanded ${o.activeActionIndex==n?`active`:`secondary`}`,textContent:()=>e.title,onclick:()=>o.activeActionIndex=n}))),()=>a[o.activeActionIndex]?.content?.(n))}function r(e){return[t.div({className:`block`},t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${e.name}/request-verification`)),t.table({className:`api-preview-table body-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`正文参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`email `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`认证记录的邮箱地址（如果存在），用于发送验证请求。`)))),t.div({className:`block m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:[{title:204,value:`null`},{title:400,value:`
                {
                  "status": 400,
                  "message": "An error occurred while validating the submitted data.",
                  "data": {
                    "email": {
                      "code": "validation_required",
                      "message": "Missing required value."
                    }
                  }
                }
            `}]})]}function i(e){return[t.div({className:`block`},t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${e.name}/confirm-verification`)),t.table({className:`api-preview-table body-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`正文参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`token `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`验证申请邮件中的令牌。`)))),t.div({className:`block m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:[{title:204,value:`null`},{title:400,value:`
                {
                  "status": 400,
                  "message": "An error occurred while validating the submitted data.",
                  "data": {
                    "token": {
                      "code": "validation_required",
                      "message": "Missing required value."
                    }
                  }
                }
            `}]})]}export{n as docsVerification};