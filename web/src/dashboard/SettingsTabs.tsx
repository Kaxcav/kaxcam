import { Card, CardContent } from '@/components/ui/card'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

import { CameraTab } from './CameraTab'
import type { TabProps } from './controls'
import { ConnectionTab } from './ConnectionTab'
import { OutputTab } from './OutputTab'

export function SettingsTabs(props: TabProps) {
  return (
    <Tabs defaultValue="camera">
      <TabsList>
        <TabsTrigger value="camera">Câmera</TabsTrigger>
        <TabsTrigger value="output">Saída</TabsTrigger>
        <TabsTrigger value="connection">Conexão</TabsTrigger>
      </TabsList>
      {(
        [
          ['camera', CameraTab],
          ['output', OutputTab],
          ['connection', ConnectionTab],
        ] as const
      ).map(([value, Tab]) => (
        <TabsContent key={value} value={value}>
          <Card size="sm">
            <CardContent className="pt-3">
              <Tab {...props} />
            </CardContent>
          </Card>
        </TabsContent>
      ))}
    </Tabs>
  )
}
