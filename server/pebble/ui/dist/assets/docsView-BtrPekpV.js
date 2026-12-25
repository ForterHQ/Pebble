import{t as e}from"./index-DdxPZX4E.js";import{t as n}from"./expandInfo-BqTfpZW5.js";import{t as r}from"./fieldsInfo-C0057ldE.js";function i(i){let a=i.viewRule===null,o={collectionId:i.id,collectionName:i.name},s=[{title:200,value:JSON.stringify(Object.assign(o,app.utils.getDummyFieldsData(i)),null,2)}];return a&&s.push({title:403,value:`
                {
                  "status": 403,
                  "message": "Only superusers can access this action.",
                  "data": {}
                }
            `}),s.push({title:404,value:`
            {
              "status": 404,
              "message": "The requested resource wasn't found.",
              "data": {}
            }
        `}),t.div({pbEvent:`apiPreviewView`,className:`content`},t.p(null,`获取一条 ${i.name} 记录。`),e([{path:`/api/collections/${i.name}/records/RECORD_ID`,auth:!0}]),t.div({className:`block m-t-base`},t.strong(null,`接口详情`)),t.div({className:`alert info api-preview-alert`},t.span({className:`label method`},`GET`),t.span({className:`path`},`/api/collections/${i.name}/records/`,t.strong(null,`:id`)),()=>{if(a)return t.small({className:`extra`},`需要在 Authorization:TOKEN 请求头中提供超级用户令牌。`)}),t.table({className:`api-preview-table path-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`路径参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`id`),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`要查看的记录 ID。`)))),t.table({className:`api-preview-table query-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`?查询参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`expand`),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,n())),t.tr(null,t.td({className:`min-width`},`fields`),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,r())))),t.div({className:`block m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:s}))}export{i as docsView};