import { test, expect, type Page } from '@playwright/test'
import type { State } from '../src/bridge'

const errors: string[] = []
test.beforeEach(({ page }) => {
  errors.length = 0
  page.on('pageerror', err => errors.push(err.message))
  page.on('console', msg => { if (msg.type()==='error') errors.push(msg.text()) })
})
test.afterEach(() => expect(errors).toEqual([]))

async function desktop(page: Page, initial = false) {
  const data: State = {
    adminIndex:{drive:'',busy:false,message:'',failed:false},
    onboarded: !initial, paused: false, busy: false,
    preferences: {theme:'system',maxMiB:100,startHidden:false,notifications:false,autoStart:false},
    roots:initial?[]:[{path:'D:\\文档',send:true},{path:'D:\\图片',send:false}],
    deny:[], chat:[], activity:[{time:'14:02:21',text:'客户端已启动'}],
    volumes:[{drive:'D:',files:13645,pending:0,errors:0,skipped:4,state:'ready',gapCount:0,gaps:[],canSupplement:false,supplemented:0}],
    model:{baseURL:initial?'':'https://api.example.test/v1',name:initial?'':'example-chat',hasKey:!initial,allowPreview:false},
    wechat:{bound:!initial,connection:initial?'unbound':'online',stage:'idle',maxMiB:100,waiting:0,name:'',bytes:0,size:0,last:'',qr:'',scanning:false,needPIN:false,error:''},
  }
  const calls: Array<[string,unknown]> = []
  await page.route('**/*', route => {
    const url = new URL(route.request().url())
    if (url.origin !== 'https://filefindagent.test') return route.abort()
    if (url.pathname === '/') return route.fulfill({path:'dist/index.html'})
    if (/^\/assets\/[a-zA-Z0-9_-]+\.(js|css)$/.test(url.pathname)) {
      return route.fulfill({path:'dist'+url.pathname})
    }
    return route.abort()
  })
  await page.route('**/wails/custom.js', route => route.fulfill({status:204}))
  await page.route('**/wails/runtime', async route=>{
    const {args}=route.request().postDataJSON()
    expect(args.methodName).toBe('filefindagent/internal/app.Bridge.Dispatch')
    const [key,raw]=args.args
    const body=JSON.parse(raw)
    let out:unknown=null
    if (key!=='state') calls.push([key, body])
    switch(key) {
      case 'state': out=data; break
      case 'pickFolder': out='D:\\文档'; break
      case 'saveRoots': data.roots=body.roots;data.deny=body.deny;break
      case 'saveModel': data.model={baseURL:body.baseURL,name:body.name,hasKey:!!body.apiKey,allowPreview:body.allowPreview};break
      case 'savePreferences': data.preferences=body;break
      case 'login': data.wechat.scanning=true;data.wechat.needPIN=true;break
      case 'pin': data.wechat={...data.wechat,scanning:false,needPIN:false,bound:true,connection:'online'};break
      case 'finishSetup': data.onboarded=true; break
      case 'clearActivity': data.activity=[];break
      case 'togglePause': data.paused=!data.paused;break
      case 'adminIndex': data.adminIndex={drive:body.drive,busy:true,message:'正在补充索引…',failed:false};break
      case 'ask':
        data.busy=body.text==='再找找'
        data.chat.push({role:'user',text:body.text,files:[],steps:[]},{
          role:'assistant',text:data.busy?'':'找到了一份最近修改的论文，已按修改时间排序。',
          steps:[
            {title:'准备对话',tool:'',args:'',result:'载入 0 轮对话，复核 0 个历史结果'},
            {title:'检索文件',tool:'search_files',args:JSON.stringify({keywords:['论文'],extensions:['pdf']}),result:'匹配 1 个文件，本页返回 1 个'},
            {title:'展示文件',tool:'show_files',args:JSON.stringify({ids:['F1']}),result:'已复核 1 个文件'},
          ],
          files:data.busy?[]:[{name:'毕业论文终稿.pdf',id:'opaque-id',size:5384721,path:'D:\\文档\\毕业论文终稿.pdf',modifiedAt:'2026-03-16T10:02:03+08:00'}]
        })
        break
      case 'stop':data.busy=false;data.chat.at(-1)!.text='已停止。';break
      case 'newChat':data.chat=[];break
    }
    await route.fulfill({json:JSON.stringify(out)})
  })
  await page.goto('/')
  return {data,calls}
}
const button=(page:Page,name:string)=>page.getByRole('button',{name,exact:true})

test('引导、文件权限、模型、配对、密钥保护',async({page},info)=>{
  const {data,calls}=await desktop(page,true)
  await expect(button(page,'添加文件夹')).toBeVisible()
  await page.screenshot({path:info.outputPath('setup.png')})
  await button(page,'添加文件夹').click()
  await expect(page.getByRole('switch')).not.toBeChecked()
  await page.getByRole('switch').check()
  await button(page,'保存并继续').click()
  await page.getByLabel('API 地址').fill('https://api.example.test/v1')
  await page.getByLabel('模型名称').fill('custom-model')
  await page.getByLabel('API 密钥').fill('private-key')
  await page.getByRole('switch').check()
  await button(page,'测试连接').click()
  await expect(page.getByText(/连接成功/)).toBeVisible()
  await button(page,'保存并继续').click()
  await button(page,'获取二维码').click()
  await page.getByLabel('微信配对码').fill('123456')
  await button(page,'确认').click()
  await button(page,'完成设置').click()
  await expect(page.getByText('想找什么文件？')).toBeVisible()
  expect(data.roots).toEqual([{path:'D:\\文档',send:true}])
  expect(calls.map(c=>c[0])).toEqual(['pickFolder','saveRoots','testModel','saveModel','login','pin','finishSetup'])
  await button(page,'模型配置').click()
  await expect(page.getByLabel('API 密钥')).toHaveValue('')
  await page.getByLabel('API 地址').fill('https://new.example.test')
  await expect(page.getByRole('switch')).not.toBeChecked()
})
test('聊天、工具详情、文件操作、停止和重置',async({page},info)=>{
  const {calls}=await desktop(page)
  const input=page.getByLabel('描述要找的文件')
  await expect(input).toBeVisible()
  await page.screenshot({path:info.outputPath('chat.png')})
  await page.getByText('帮我找上个月修改过的论文 PDF').click()
  await input.press('Shift+Enter')
  await expect(input).toHaveValue(/PDF\n/)
  await input.press('Enter')
  await page.getByText(/处理过程/).click()
  await page.getByText('search_files').click()
  await expect(page.getByText('匹配 1 个文件，本页返回 1 个')).toBeVisible()
  await page.setViewportSize({width:1040,height:940})
  await page.screenshot({path:info.outputPath('tools.png')})
  await page.setViewportSize({width:1000,height:680})
  await page.getByText(/处理过程/).click()
  for (const name of ['打开文件','打开所在文件夹','复制路径']) await button(page,name).click()
  await expect(page.getByText('已复制文件路径')).toBeVisible()
  expect(calls.slice(1)).toEqual(['open','reveal','copy'].map(action=>[action,{id:'opaque-id'}]))
  await input.fill('再找找')
  await input.press('Enter')
  await button(page,'停止查找').click()
  await expect(page.getByText('已停止。')).toBeVisible()
  await button(page,'新建对话').click()
  await page.getByRole('dialog').getByRole('button',{name:'新建对话'}).click()
  await expect(page.getByText('想找什么文件？')).toBeVisible()
})
test('整盘检索跳过受限目录，其余文件可查，异常明细按盘折叠',async({page},info)=>{
  const {data}=await desktop(page)
  data.roots=[{path:'C:\\',send:true}]
  const volume = {...data.volumes[0],drive:'C:',state:'partial',files:791,gapCount:203,canSupplement:true,supplemented:32,
    gaps:[{path:'C:\\System Volume Information',reason:'无权访问'},
      {path:'C:\\Program Files\\WindowsApps',reason:'无法读取目录'}]}
  data.volumes=[volume]
  await button(page,'运行概览').click()
  const overview=page.getByRole('button',{name:/文件索引/})
  await expect(overview).toContainText('可检索 791 个文件 · 跳过 203 个目录')
  await overview.click()
  await expect(page.getByText(/其余已索引文件仍可查找/)).toBeVisible()
  await expect(page.getByText(/另补充了 32 个文件的元数据/)).toBeVisible()
  const details = page.getByText('未索引目录（203）')
  const path = page.getByText('C:\\Program Files\\WindowsApps')
  await expect(path).toBeHidden()
  await details.click()
  await expect(path).toBeVisible()
  await expect(page.getByText('无权访问')).toBeVisible()
  await expect(page.getByText('仅显示前 2 个目录')).toBeVisible()
  await page.setViewportSize({width:1000,height:870})
  await page.screenshot({path:info.outputPath('gaps.png')})
  data.volumes.push({...data.volumes[0],drive:'E:',state:'offline',gapCount:0,gaps:[]})
  await expect(page.getByText(/当前无法检索此盘/)).toBeVisible()
  await expect(path).toBeVisible()
  await details.click()
  await expect(path).toBeHidden()
  data.volumes.push({...volume,drive:'F:',state:'building',gapCount:0,gaps:[]},
    {...volume,drive:'G:',state:'unavailable',gapCount:1,gaps:[{path:'G:\\Docs',reason:'目录不存在'}]})
  await expect(page.getByText(/G:.*目录不可用/)).toBeVisible()
  await page.getByText('未索引目录（1）').click()
  await expect(page.getByText('目录不存在')).toBeVisible()
  await expect(path).toBeHidden()
  await button(page,'运行概览').click()
  await expect(overview).toContainText('可检索 791 个文件 · 跳过 203 个目录 · E: 已离线 · F: 正在索引 · G: 目录不可用')
})
test('仅受限子目录可请求单次管理员补查，确认后仅传盘符',async({page},info)=>{
  const {data,calls}=await desktop(page)
  const v={...data.volumes[0],canSupplement:true,gapCount:1,gaps:[{path:'D:\\资料',reason:'无权访问'}]}
  data.volumes=[{...v,state:'partial'},{...v,drive:'E:',state:'catching_up'},
    {...v,drive:'F:',state:'unavailable'},{...v,drive:'G:',state:'offline'},
    {...v,drive:'H:',state:'building'},{...v,drive:'I:',state:'partial',gapCount:0,gaps:[]},
    {...v,drive:'J:',state:'partial',canSupplement:false}]
  await button(page,'文件管理').click()
  const admin=button(page,'获取管理员权限')
  await expect(admin).toHaveCount(2)
  await expect(page.getByText(/所选根目录无法读取/)).toBeVisible()
  await admin.first().click()
  const dialog=page.getByRole('dialog')
  await expect(dialog).toContainText('仅本次补查')
  await expect(dialog).toContainText('不提升微信取件权限')
  await expect(dialog).toContainText('仍可能无法访问')
  await dialog.getByRole('button',{name:'取消'}).click()
  expect(calls).toHaveLength(0)
  await admin.first().click()
  await page.screenshot({path:info.outputPath('confirm.png')})
  await dialog.getByRole('button',{name:'继续授权'}).click()
  await expect(page.getByRole('status')).toContainText('正在补充索引')
  await expect(admin.first()).toBeDisabled()
  await expect(admin.last()).toBeDisabled()
  expect(calls).toEqual([['adminIndex',{drive:'D:'}]])
  data.adminIndex={drive:'D:',busy:false,message:'已取消管理员授权。',failed:true}
  await expect(page.getByRole('status')).toHaveClass(/danger/)
  await expect(page.getByRole('status')).toContainText('已取消管理员授权。')
  await admin.last().click()
  await dialog.getByRole('button',{name:'继续授权'}).click()
  await expect(admin.first()).toBeDisabled()
  expect(calls.at(-1)).toEqual(['adminIndex',{drive:'E:'}])
  data.adminIndex={drive:'E:',busy:false,message:'已补充索引。',failed:false}
  data.volumes[1]={...v,drive:'E:',state:'ready',gapCount:0,gaps:[]}
  await expect(admin).toHaveCount(1)
  await expect(page.getByRole('status')).toContainText('已补充索引。')
  await expect(admin).toBeEnabled()
})
test('托盘设置、暗色、活动及暂停',async({page},info)=>{
  await desktop(page)
  await button(page,'运行概览').click()
  await button(page,'暂停微信服务').click()
  await expect(button(page,'恢复微信服务')).toBeVisible()
  await button(page,'查看全部').click()
  await button(page,'清空记录').click()
  await page.getByRole('dialog').getByRole('button',{name:'清空记录'}).click()
  await expect(page.getByText('暂无活动记录')).toBeVisible()
  await page.evaluate(()=>window.dispatchEvent(new Event('filefindagent:settings')))
  await page.getByRole('combobox').selectOption('dark')
  await button(page,'保存设置').click()
  await expect(page.locator('html')).toHaveAttribute('data-theme','dark')
  await button(page,'关闭提示').click()
  await button(page,'文件管理').click()
  await expect(page.getByText('D:\\文档')).toBeVisible()
  await page.screenshot({path:info.outputPath('folders.png')})
  for(const name of ['模型配置','运行概览','微信连接','设置','智能查找']){
    await button(page,name).click()
    expect(await page.locator('main').evaluate(el=>el.scrollWidth<=el.clientWidth)).toBeTruthy()
  }
})
