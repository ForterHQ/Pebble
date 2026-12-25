import{t as e}from"./index-DdxPZX4E.js";import{t as n}from"./expandInfo-BqTfpZW5.js";import{t as r}from"./fieldsInfo-C0057ldE.js";function i(i){let a={collectionId:i.id,collectionName:i.name},o=[{title:200,value:JSON.stringify({token:`...JWT...`,record:Object.assign(a,app.utils.getDummyFieldsData(i))},null,2)},{title:401,value:`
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
            `},{title:404,value:`
                {
                  "status": 404,
                  "message": "Missing auth record context.",
                  "data": {}
                }
            `}];return t.div({pbEvent:`apiPreviewAuthRefresh`,className:`content`},t.p(null,`为已认证的记录返回新的认证响应（令牌和记录数据）。`),t.p(null,`通常在页面或屏幕重新加载时调用此方法，以确保先前存储的`,t.code(null,`pb.authStore`),`仍然有效且为最新状态。`),e([{method:`POST`,path:`/api/collections/${i.name}/auth-refresh`,auth:!0}]),t.div({className:`m-t-base`},t.strong(null,`接口详情`)),t.div({className:`alert success api-preview-alert`},t.span({className:`label method`},`POST`),t.span({className:`path`},`/api/collections/${i.name}/auth-refresh`),t.small({className:`extra`},`需要`,t.br(),`Authorization:TOKEN 请求头`)),t.table({className:`api-preview-table query-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`?查询参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`expand`),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,n())),t.tr(null,t.td({className:`min-width`},`fields`),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,r())))),t.div({className:`m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:o}))}export{i as docsAuthRefresh};