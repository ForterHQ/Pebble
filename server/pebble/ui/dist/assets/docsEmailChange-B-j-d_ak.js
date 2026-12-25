import{t as e}from"./index-Dqz8jG94.js";function n(n){let a=[{title:`申请变更邮箱`,content:r},{title:`确认变更邮箱`,content:i}],o=store({activeActionIndex:0});return t.div({pbEvent:`apiPreviewEmailChange`,className:`content`},t.p(null,`发送${n.name}邮箱变更申请。`),t.p(null,`邮箱变更成功后，该记录此前签发的所有认证令牌都会失效；如果用户尚未验证，也会将其标记为已验证。`),e([{label:`申请变更邮箱`,method:`POST`,path:`/api/collections/${n.name}/request-email-change`,auth:!0,body:{newEmail:`new@example.com`}},{label:`用发送到新邮箱的令牌确认变更`,method:`POST`,path:`/api/collections/${n.name}/confirm-email-change`,body:{token:`EMAIL_TOKEN`,password:`CURRENT_PASSWORD`}}]),t.nav({className:`btns m-t-base m-b-sm`},()=>a.map((e,n)=>t.button({type:`button`,className:()=>`btn sm expanded ${o.activeActionIndex==n?`active`:`secondary`}`,textContent:()=>e.title,onclick:()=>o.activeActionIndex=n}))),()=>a[o.activeActionIndex]?.content?.(n))}function r(e){return[t.div({className:`block`},t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${e.name}/request-email-change`),t.small({className:`extra`},`需要`,t.br(),`Authorization:TOKEN 请求头`)),t.table({className:`api-preview-table body-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`正文参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`newEmail `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`用于申请变更邮箱的新地址。`)))),t.div({className:`block m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:[{title:204,value:`null`},{title:400,value:`
                {
                  "status": 400,
                  "message": "An error occurred while validating the submitted data.",
                  "data": {
                    "newEmail": {
                      "code": "validation_required",
                      "message": "Missing required value."
                    }
                  }
                }
            `},{title:401,value:`
                {
                  "status": 401,
                  "message": "The request requires valid record authorization token to be set.",
                  "data": {}
                }
            `},{title:403,value:`
                {
                  "status": 403,
                  "message": "The authorized record model is not allowed to perform this action.",
                  "data": {}
                }
            `}]})]}function i(e){return[t.div({className:`block`},t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${e.name}/confirm-email-change`)),t.table({className:`api-preview-table body-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`正文参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`token `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`邮箱变更申请邮件中的令牌。`)),t.tr(null,t.td({className:`min-width`},`password `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`用于确认邮箱变更的账号密码。`)))),t.div({className:`block m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:[{title:204,value:`null`},{title:400,value:`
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
            `}]})]}export{n as docsEmailChange};