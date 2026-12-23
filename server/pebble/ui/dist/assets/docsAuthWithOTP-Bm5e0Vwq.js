import{t as e}from"./index-LgykB8Hg.js";import{t as n}from"./expandInfo-BqTfpZW5.js";import{t as r}from"./fieldsInfo-C0057ldE.js";function i(n){let r=[{title:`申请一次性验证码`,content:a},{title:`使用一次性验证码登录`,content:o}],i=store({activeActionIndex:0});return t.div({pbEvent:`apiPreviewAuthWithOTP`,className:`content`},t.p(null,`使用一次性或短时有效密码（OTP）进行认证。`),t.p(null,`认证成功后，用户也会被标记为已验证（OTP 通过邮箱发送且用户尚未验证时）。`),t.p(null,`请注意，请求 OTP 时会返回`,t.code(null,`otpId`),`即使该邮箱对应的用户不存在也会返回此响应，以降低账号枚举风险。`),e([{label:`申请一次性验证码`,method:`POST`,path:`/api/collections/${n.name}/request-otp`,body:{email:`test@example.com`}},{label:`使用上一步返回的 otpId 和邮件中的验证码登录`,method:`POST`,path:`/api/collections/${n.name}/auth-with-otp`,body:{otpId:`OTP_ID`,password:`OTP_CODE`}}]),t.nav({className:`btns m-t-base m-b-sm`},()=>r.map((e,n)=>t.button({type:`button`,className:()=>`btn sm expanded ${i.activeActionIndex==n?`active`:`secondary`}`,textContent:()=>e.title,onclick:()=>i.activeActionIndex=n}))),()=>r[i.activeActionIndex]?.content?.(n))}function a(e){return[t.div(null,t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${e.name}/request-otp`)),t.table({className:`api-preview-table body-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`正文参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`email `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`认证记录的邮箱地址（如果存在），用于发送 OTP 请求。`)))),t.div({className:`m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:[{title:200,value:`
                {
                  "otpId": "njvv1b1lkdbpp3m"
                }
            `},{title:400,value:`
                {
                  "status": 400,
                  "message": "An error occurred while validating the submitted data.",
                  "data": {
                    "email": {
                      "code": "validation_is_email",
                      "message": "Must be a valid email address."
                    }
                  }
                }
            `},{title:429,value:`
                {
                  "status": 429,
                  "message": "You've send too many OTP requests, please try again later.",
                  "data": {}
                }
            `}]})]}function o(e){let i={collectionId:e.id,collectionName:e.name},a=[{title:200,value:JSON.stringify({token:`...JWT...`,record:Object.assign(i,app.utils.getDummyFieldsData(e))},null,2)},{title:400,value:`
                {
                  "status": 400,
                  "message": "Failed to authenticate.",
                  "data": {
                    "otpId": {
                      "code": "validation_required",
                      "message": "Missing required value."
                    }
                  }
                }
            `}];return[t.div(null,t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${e.name}/auth-with-otp`)),t.table({className:`api-preview-table body-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`正文参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`otpId `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`OTP 请求的 ID。`)),t.tr(null,t.td({className:`min-width`},`password `,t.em(null,`（必填）`)),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`OTP 请求返回的一次性或短时有效密码。`)))),t.table({className:`api-preview-table query-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`?查询参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`expand`),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,n())),t.tr(null,t.td({className:`min-width`},`fields`),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,r())))),t.div({className:`m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:a})]}export{i as docsAuthWithOTP};