import{t as e}from"./index-Dqz8jG94.js";function n(n){let r=n.deleteRule===null,i=[{title:204,value:`null`},{title:400,value:`
                {
                  "status": 400,
                  "message": "Failed to delete record. Make sure that the record is not part of a required relation reference.",
                  "data": {}
                }
            `}];return r&&i.push({title:403,value:`
                {
                  "status": 403,
                  "message": "Only superusers can access this action.",
                  "data": {}
                }
            `}),i.push({title:404,value:`
            {
              "status": 404,
              "message": "The requested resource wasn't found.",
              "data": {}
            }
        `}),t.div({pbEvent:`apiPreviewDelete`,className:`content`},t.p(null,`删除一条 ${n.name} 记录。`),e([{method:`DELETE`,path:`/api/collections/${n.name}/records/RECORD_ID`,auth:!0}]),t.div({className:`block m-t-base`},t.strong(null,`接口详情`)),t.div({className:`alert danger api-preview-alert`},t.span({className:`label method`},`DELETE`),t.span({className:`path`},`/api/collections/${n.name}/records/`,t.strong(null,`:id`)),()=>{if(r)return t.small({className:`extra`},`需要在 Authorization:TOKEN 请求头中提供超级用户令牌。`)}),t.table({className:`api-preview-table path-params`},t.thead(null,t.tr(null,t.th({className:`min-width txt-primary`},`路径参数`),t.th({className:`min-width`},`类型`),t.th(null,`说明`))),t.tbody(null,t.tr(null,t.td({className:`min-width`},`id`),t.td({className:`min-width`},t.span({className:`label`},`String`)),t.td(null,`要删除的记录 ID。`)))),t.div({className:`block m-t-base m-b-sm`},t.strong(null,`响应示例`)),app.components.codeBlockTabs({tabs:i}))}export{n as docsDelete};