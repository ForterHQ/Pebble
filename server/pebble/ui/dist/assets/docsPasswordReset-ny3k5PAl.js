import{t as e}from"./index-Dqz8jG94.js";function n(n){let a=[{title:`申请重置密码`,content:r},{title:`确认重置密码`,content:i}],o=store({activeActionIndex:0});return t.div({pbEvent:`apiPreviewPasswordReset`,className:`content`},t.p(null,`发送${n.name}密码重置申请邮件。`),t.p(null,`密码重置成功后，该记录此前签发的所有认证令牌都会失效；如果用户尚未验证，也会将其标记为已验证。`),e([{label:`申请重置密码`,method:`POST`,path:`/api/collections/${n.name}/request-password-reset`,body:{email:`test@example.com`}},{label:`用邮件中的令牌确认修改密码`,method:`POST`,path:`/api/collections/${n.name}/confirm-password-reset`,body:{token:`EMAIL_TOKEN`,password:`NEW_PASSWORD`,passwordConfirm:`NEW_PASSWORD`}}]),t.nav({className:`btns m-t-base m-b-sm`},()=>a.map((e,n)=>t.button({type:`button`,className:()=>`btn sm expanded ${o.activeActionIndex==n?`active`:`secondary`}`,textContent:()=>e.title,onclick:()=>o.activeActionIndex=n}))),()=>a[o.activeActionIndex]?.content?.(n))}function r(e){return[t.div({className:`block`},t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${e.name}/request-password-reset`)),t.table({className:`api-preview-table body-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`正文参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`email `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`认证记录的邮箱地址（如果存在），用于发送密码重置请求。`)))),t.div({className:`block m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:[{title:204,value:`null`},{title:400,value:`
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
            `}]})]}function i(e){return[t.div({className:`block`},t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${e.name}/confirm-password-reset`)),t.table({className:`api-preview-table body-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`正文参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`token `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`密码重置申请邮件中的令牌。`)),t.tr(null,t.td({className:`min-width`},`password `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`要设置的新密码。`)),t.tr(null,t.td({className:`min-width`},`passwordConfirm `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`再次输入新密码以确认。`)))),t.div({className:`block m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:[{title:204,value:`null`},{title:400,value:`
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
            `}]})]}export{n as docsPasswordReset};